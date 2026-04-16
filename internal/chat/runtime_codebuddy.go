package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	catalogdomain "github.com/BetterAndBetterII/openase/internal/domain/catalog"
	"github.com/BetterAndBetterII/openase/internal/provider"
)

// CodeBuddyRuntime implements the Runtime, projectConversationInterruptRuntime,
// and projectConversationTurnStopRuntime interfaces for the CodeBuddy CLI agent.
//
// CodeBuddy uses a stream-json NDJSON protocol similar to Claude Code:
//   - Input: prompt via -p flag with --output-format stream-json
//   - Output: NDJSON lines on stdout (init, user, assistant, result messages)
//   - Session resume: --resume <sessionID> flag
//   - Permission bypass: -y / --dangerously-skip-permissions
type CodeBuddyRuntime struct {
	processManager provider.AgentCLIProcessManager
	secretResolver RuntimeEnvironmentResolver
	mu             sync.Mutex
	sessions       map[SessionID]*codebuddyRuntimeSession
}

type codebuddyRuntimeSession struct {
	nativeSessionID string
	cancel          context.CancelFunc
	turnsUsed       int
}

func NewCodeBuddyRuntime(processManager provider.AgentCLIProcessManager) *CodeBuddyRuntime {
	if processManager == nil {
		return nil
	}

	return &CodeBuddyRuntime{processManager: processManager}
}

func (r *CodeBuddyRuntime) ConfigureSecretResolver(resolver RuntimeEnvironmentResolver) {
	if r == nil {
		return
	}
	r.secretResolver = resolver
}

func (r *CodeBuddyRuntime) Supports(providerItem catalogdomain.AgentProvider) bool {
	return r != nil &&
		r.processManager != nil &&
		providerItem.AdapterType == catalogdomain.AgentProviderAdapterTypeCodebuddyCLI
}

func (r *CodeBuddyRuntime) StartTurn(ctx context.Context, input RuntimeTurnInput) (TurnStream, error) {
	if !r.Supports(input.Provider) {
		return TurnStream{}, fmt.Errorf("%w: %s", ErrProviderUnsupported, input.Provider.AdapterType)
	}

	return r.startSessionTurn(ctx, input)
}

func (r *CodeBuddyRuntime) RespondInterrupt(
	ctx context.Context,
	input RuntimeInterruptResponseInput,
) (TurnStream, error) {
	if !r.Supports(input.Provider) {
		return TurnStream{}, fmt.Errorf("%w: %s", ErrProviderUnsupported, input.Provider.AdapterType)
	}

	message, err := buildCodeBuddyInterruptResponsePrompt(input)
	if err != nil {
		return TurnStream{}, err
	}

	return r.startSessionTurn(ctx, RuntimeTurnInput{
		SessionID:              input.SessionID,
		ProjectID:              input.ProjectID,
		TicketID:               input.TicketID,
		WorkflowID:             input.WorkflowID,
		AgentID:                input.AgentID,
		Provider:               input.Provider,
		Message:                message,
		WorkingDirectory:       input.WorkingDirectory,
		Environment:            append([]string(nil), input.Environment...),
		ResumeProviderThreadID: input.ResumeProviderThreadID,
		ResumeProviderTurnID:   input.ResumeProviderTurnID,
		PersistentConversation: input.PersistentConversation,
	})
}

func (r *CodeBuddyRuntime) startSessionTurn(ctx context.Context, input RuntimeTurnInput) (TurnStream, error) {
	if err := ctx.Err(); err != nil {
		return TurnStream{}, err
	}

	command, err := provider.ParseAgentCLICommand(input.Provider.CliCommand)
	if err != nil {
		return TurnStream{}, err
	}

	var workingDirectory *provider.AbsolutePath
	if input.WorkingDirectory != "" {
		workingDirectory = &input.WorkingDirectory
	}

	environment, err := resolveRuntimeEnvironment(ctx, r.secretResolver, input)
	if err != nil {
		return TurnStream{}, err
	}

	resumeSessionID := r.resolveResumeSessionID(input)

	processSpec, err := provider.NewAgentCLIProcessSpec(
		command,
		buildCodeBuddyArgs(
			input.Provider.CliArgs,
			input.Provider.ModelName,
			input.Provider.PermissionProfile,
			input.Message,
			resumeSessionID,
		),
		workingDirectory,
		environment,
	)
	if err != nil {
		return TurnStream{}, err
	}

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	process, err := r.processManager.Start(runCtx, processSpec)
	if err != nil {
		cancel()
		return TurnStream{}, fmt.Errorf("start codebuddy chat turn: %w", err)
	}
	if stdin := process.Stdin(); stdin != nil {
		if err := stdin.Close(); err != nil {
			cancel()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer stopCancel()
			_ = process.Stop(stopCtx)
			return TurnStream{}, fmt.Errorf("close codebuddy stdin: %w", err)
		}
	}

	r.setCancel(input.SessionID, cancel)

	events := make(chan StreamEvent, 64)
	go r.collectTurn(runCtx, input.SessionID, input.Provider, input.MaxTurns, process, events)

	return TurnStream{Events: events}, nil
}

func (r *CodeBuddyRuntime) CloseSession(sessionID SessionID) bool {
	r.mu.Lock()
	state := r.sessions[sessionID]
	if state != nil {
		delete(r.sessions, sessionID)
	}
	r.mu.Unlock()

	if state == nil {
		return false
	}

	if state.cancel != nil {
		state.cancel()
	}

	return true
}

func (r *CodeBuddyRuntime) InterruptTurn(
	_ context.Context,
	sessionID SessionID,
) (RuntimeSessionAnchor, error) {
	anchor := r.SessionAnchor(sessionID)

	r.mu.Lock()
	state := r.sessions[sessionID]
	cancel := context.CancelFunc(nil)
	if state != nil {
		cancel = state.cancel
	}
	r.mu.Unlock()

	if cancel == nil {
		return RuntimeSessionAnchor{}, fmt.Errorf("codebuddy chat session %s is not running", sessionID)
	}
	cancel()
	return anchor, nil
}

func (r *CodeBuddyRuntime) SessionAnchor(sessionID SessionID) RuntimeSessionAnchor {
	r.mu.Lock()
	defer r.mu.Unlock()

	state := r.sessions[sessionID]
	if state == nil || state.nativeSessionID == "" {
		return RuntimeSessionAnchor{}
	}

	return RuntimeSessionAnchor{
		ProviderThreadID:      state.nativeSessionID,
		ProviderAnchorID:      state.nativeSessionID,
		ProviderAnchorKind:    "session",
		ProviderTurnSupported: false,
	}
}

func (r *CodeBuddyRuntime) session(sessionID SessionID) *codebuddyRuntimeSession {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.sessions == nil {
		r.sessions = make(map[SessionID]*codebuddyRuntimeSession)
	}

	state := r.sessions[sessionID]
	if state == nil {
		state = &codebuddyRuntimeSession{}
		r.sessions[sessionID] = state
	}

	return state
}

func (r *CodeBuddyRuntime) setCancel(sessionID SessionID, cancel context.CancelFunc) {
	r.mu.Lock()
	if r.sessions == nil {
		r.sessions = make(map[SessionID]*codebuddyRuntimeSession)
	}
	state := r.sessions[sessionID]
	if state == nil {
		state = &codebuddyRuntimeSession{}
		r.sessions[sessionID] = state
	}
	state.cancel = cancel
	r.mu.Unlock()
}

func (r *CodeBuddyRuntime) clearCancel(sessionID SessionID) {
	r.mu.Lock()
	if r.sessions != nil {
		if state := r.sessions[sessionID]; state != nil {
			state.cancel = nil
		}
	}
	r.mu.Unlock()
}

func (r *CodeBuddyRuntime) resolveResumeSessionID(input RuntimeTurnInput) string {
	if trimmed := strings.TrimSpace(input.ResumeProviderThreadID); trimmed != "" {
		return trimmed
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.sessions == nil {
		return ""
	}
	state := r.sessions[input.SessionID]
	if state == nil {
		return ""
	}
	return state.nativeSessionID
}

func (r *CodeBuddyRuntime) collectTurn(
	ctx context.Context,
	sessionID SessionID,
	providerItem catalogdomain.AgentProvider,
	maxTurns int,
	process provider.AgentCLIProcess,
	events chan<- StreamEvent,
) {
	defer close(events)
	defer r.clearCancel(sessionID)

	stopDone := make(chan struct{})
	defer close(stopDone)
	go func() {
		select {
		case <-ctx.Done():
			stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stopCancel()
			_ = process.Stop(stopCtx)
		case <-stopDone:
		}
	}()

	stdout := process.Stdout()
	stderr := process.Stderr()

	var stderrBytes []byte
	var stderrErr error
	var stderrWG sync.WaitGroup
	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		stderrBytes, stderrErr = io.ReadAll(stderr)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	state := r.session(sessionID)
	var usageInfo *provider.CLIUsage
	var gotResult bool

	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var msg codebuddyStreamMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			events <- StreamEvent{Event: "error", Payload: errorPayload{Message: fmt.Sprintf("parse codebuddy stream: %v", err)}}
			return
		}

		switch msg.Type {
		case "system":
			if msg.Subtype == "init" && msg.SessionID != "" {
				r.mu.Lock()
				state.nativeSessionID = msg.SessionID
				r.mu.Unlock()
				events <- StreamEvent{
					Event: "session_anchor",
					Payload: RuntimeSessionAnchor{
						ProviderThreadID:      msg.SessionID,
						ProviderAnchorID:      msg.SessionID,
						ProviderAnchorKind:    "session",
						ProviderTurnSupported: false,
					},
				}
			}

		case "assistant":
			content := extractCodeBuddyMessageContent(msg)
			if content != "" {
				for _, item := range normalizeAssistantText(content) {
					events <- item
				}
			}
			for _, toolUse := range extractCodeBuddyToolUses(msg) {
				events <- newTaskMessageEvent(chatMessageTypeTaskNotification, map[string]any{
					"provider":  "codebuddy",
					"tool":      toolUse.name,
					"tool_id":   toolUse.id,
					"arguments": toolUse.input,
				})
			}

		case "user":
			for _, toolResult := range extractCodeBuddyToolResults(msg) {
				payload := map[string]any{
					"provider": "codebuddy",
					"tool_id":  toolResult.toolUseID,
					"text":     toolResult.text,
				}
				if toolResult.isError {
					payload["is_error"] = true
				}
				events <- newTaskMessageEvent(chatMessageTypeTaskProgress, payload)
			}

		case "result":
			gotResult = true
			if msg.IsError {
				messageText := extractCodeBuddyResultError(msg)
				if messageText == "" {
					messageText = "codebuddy chat turn failed"
				}
				events <- StreamEvent{Event: "error", Payload: errorPayload{Message: messageText}}
				return
			}

			parsedUsage := parseCodeBuddyUsage(msg)
			usageInfo = parsedUsage

			r.mu.Lock()
			state.turnsUsed++
			turnsUsed := state.turnsUsed
			r.mu.Unlock()

			costUSD := resolveCLIUsageCostUSD(providerItem, usageInfo)
			if payload := runtimeTokenUsagePayloadFromCLIUsage(usageInfo, costUSD); payload != nil {
				events <- StreamEvent{Event: "token_usage_updated", Payload: *payload}
			}
			events <- StreamEvent{
				Event: "done",
				Payload: donePayload{
					SessionID:      sessionID.String(),
					CostUSD:        costUSD,
					TurnsUsed:      turnsUsed,
					TurnsRemaining: remainingTurns(maxTurns, turnsUsed),
				},
			}
			return
		}
	}
	if err := scanner.Err(); err != nil {
		events <- StreamEvent{Event: "error", Payload: errorPayload{Message: fmt.Sprintf("read codebuddy stream-json stdout: %v", err)}}
		return
	}

	waitErr := process.Wait()
	stderrWG.Wait()

	if stderrErr != nil {
		events <- StreamEvent{Event: "error", Payload: errorPayload{Message: stderrErr.Error()}}
		return
	}
	if ctx.Err() != nil {
		return
	}
	if waitErr != nil {
		messageText := strings.TrimSpace(string(stderrBytes))
		if messageText == "" {
			messageText = waitErr.Error()
		}
		events <- StreamEvent{Event: "error", Payload: errorPayload{Message: messageText}}
		return
	}
	if !gotResult {
		events <- StreamEvent{Event: "error", Payload: errorPayload{Message: "codebuddy stream-json ended without a result event"}}
	}
}

// --- CLI args ---

func buildCodeBuddyArgs(
	cliArgs []string,
	modelName string,
	profile catalogdomain.AgentProviderPermissionProfile,
	prompt string,
	resumeSessionID string,
) []string {
	args := append([]string(nil), cliArgs...)
	if strings.TrimSpace(modelName) != "" && !hasCodeBuddyModelFlag(args) {
		args = append(args, "--model", modelName)
	}
	if normalizeRuntimePermissionProfile(profile) == catalogdomain.AgentProviderPermissionProfileUnrestricted &&
		!hasCodeBuddyPermissionBypassArg(args) {
		args = append(args, "-y")
	}
	if trimmed := strings.TrimSpace(resumeSessionID); trimmed != "" {
		args = append(args, "--resume", trimmed)
	}
	args = append(args, "-p", prompt, "--output-format", "stream-json")
	return args
}

func hasCodeBuddyModelFlag(args []string) bool {
	for index, arg := range args {
		switch {
		case arg == "--model" && index+1 < len(args):
			return true
		case strings.HasPrefix(arg, "--model="):
			return true
		}
	}
	return false
}

func hasCodeBuddyPermissionBypassArg(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-y", "--dangerously-skip-permissions":
			return true
		}
		if arg == "--permission-mode" || strings.HasPrefix(arg, "--permission-mode=") {
			return true
		}
	}
	return false
}

// --- stream-json message types ---

type codebuddyStreamMessage struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	Message   json.RawMessage `json:"message,omitempty"`
	Result    string          `json:"result,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Usage     json.RawMessage `json:"usage,omitempty"`
	CostUSD   *float64        `json:"total_cost_usd,omitempty"`
	NumTurns  int             `json:"num_turns,omitempty"`
	Duration  json.RawMessage `json:"duration_ms,omitempty"`
}

type codebuddyToolUse struct {
	name  string
	id    string
	input map[string]any
}

type codebuddyToolResult struct {
	toolUseID string
	text      string
	isError   bool
}

func extractCodeBuddyMessageContent(msg codebuddyStreamMessage) string {
	if msg.Message == nil {
		return ""
	}

	var envelope struct {
		Content json.RawMessage `json:"content"`
		Role    string          `json:"role"`
	}
	if err := json.Unmarshal(msg.Message, &envelope); err != nil {
		return ""
	}

	// Content can be a string or array of blocks
	var textContent string
	if err := json.Unmarshal(envelope.Content, &textContent); err == nil {
		return strings.TrimSpace(textContent)
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(envelope.Content, &blocks); err != nil {
		return ""
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			texts = append(texts, strings.TrimSpace(block.Text))
		}
	}
	return strings.Join(texts, "\n\n")
}

func extractCodeBuddyToolUses(msg codebuddyStreamMessage) []codebuddyToolUse {
	if msg.Message == nil {
		return nil
	}

	var envelope struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msg.Message, &envelope); err != nil {
		return nil
	}

	var blocks []struct {
		Type  string         `json:"type"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	}
	if err := json.Unmarshal(envelope.Content, &blocks); err != nil {
		return nil
	}

	var results []codebuddyToolUse
	for _, block := range blocks {
		if block.Type == "tool_use" || block.Type == "server_tool_use" || block.Type == "mcp_tool_use" {
			results = append(results, codebuddyToolUse{
				name:  block.Name,
				id:    block.ID,
				input: block.Input,
			})
		}
	}
	return results
}

func extractCodeBuddyToolResults(msg codebuddyStreamMessage) []codebuddyToolResult {
	if msg.Message == nil {
		return nil
	}

	var envelope struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msg.Message, &envelope); err != nil {
		return nil
	}

	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if err := json.Unmarshal(envelope.Content, &blocks); err != nil {
		return nil
	}

	var results []codebuddyToolResult
	for _, block := range blocks {
		if block.Type != "tool_result" {
			continue
		}
		text := extractCodeBuddyToolResultText(block.Content)
		results = append(results, codebuddyToolResult{
			toolUseID: block.ToolUseID,
			text:      text,
			isError:   block.IsError,
		})
	}
	return results
}

func extractCodeBuddyToolResultText(content json.RawMessage) string {
	if content == nil {
		return ""
	}

	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return strings.TrimSpace(text)
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return ""
	}

	var texts []string
	for _, block := range blocks {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			texts = append(texts, strings.TrimSpace(block.Text))
		}
	}
	return strings.Join(texts, "\n")
}

func extractCodeBuddyResultError(msg codebuddyStreamMessage) string {
	if strings.TrimSpace(msg.Result) != "" {
		return msg.Result
	}

	if msg.Message == nil {
		return ""
	}

	var envelope struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msg.Message, &envelope); err != nil {
		return ""
	}

	return extractCodeBuddyToolResultText(envelope.Content)
}

func parseCodeBuddyUsage(msg codebuddyStreamMessage) *provider.CLIUsage {
	if msg.Usage == nil {
		return nil
	}

	var usage provider.CLIUsage
	if err := json.Unmarshal(msg.Usage, &usage); err != nil {
		return nil
	}

	if msg.CostUSD != nil {
		usage.CostUSD = msg.CostUSD
	}

	return &usage
}

func buildCodeBuddyInterruptResponsePrompt(input RuntimeInterruptResponseInput) (string, error) {
	decision := strings.TrimSpace(input.Decision)
	if decision == "" && len(input.Answer) == 0 {
		return "", fmt.Errorf("codebuddy interrupt response must include a decision or answer")
	}

	responsePayload := map[string]any{
		"request_id": input.RequestID,
		"kind":       input.Kind,
	}
	if decision != "" {
		responsePayload["decision"] = decision
	}
	if len(input.Answer) > 0 {
		responsePayload["answer"] = cloneAnyMap(input.Answer)
	}
	if nested := cloneAnyMap(input.Payload); len(nested) > 0 {
		responsePayload["pending_action"] = nested
	}

	encoded, err := json.MarshalIndent(responsePayload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode codebuddy interrupt response: %w", err)
	}

	return strings.TrimSpace(strings.Join([]string{
		"OpenASE interrupt response.",
		"Treat this as the user's response to the currently pending action.",
		"Resume the interrupted session, apply the response below, and continue.",
		string(encoded),
	}, "\n\n")), nil
}
