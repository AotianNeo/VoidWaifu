package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

var allowedCLIEngines = map[string]struct{}{
	"codex":  {},
	"claude": {},
	"grok":   {},
	"agy":    {},
}

var allowedSandboxes = map[string]struct{}{
	"read-only":          {},
	"workspace-write":    {},
	"danger-full-access": {},
}

var allowedReasoningEfforts = map[string]struct{}{
	"none":    {},
	"minimal": {},
	"low":     {},
	"medium":  {},
	"high":    {},
	"xhigh":   {},
	"max":     {},
}

// DetectCLIProviders checks PATH availability for the four allow-listed CLI engines:
// codex, claude, grok, and agy.
func DetectCLIProviders() map[string]bool {
	engines := []string{"codex", "claude", "grok", "agy"}
	out := make(map[string]bool, len(engines))
	for _, eng := range engines {
		_, err := exec.LookPath(eng)
		out[eng] = err == nil
	}
	return out
}

func curatedModelsForEngine(engine, provider string) []ModelInfo {
	switch engine {
	case "codex":
		return []ModelInfo{
			{ID: "gpt-5.4", OwnedBy: "codex-cli", Provider: provider},
			{ID: "gpt-5.3-codex", OwnedBy: "codex-cli", Provider: provider},
			{ID: "o3", OwnedBy: "codex-cli", Provider: provider},
			{ID: "o4-mini", OwnedBy: "codex-cli", Provider: provider},
		}
	case "claude":
		return []ModelInfo{
			{ID: "claude-sonnet-4-6", OwnedBy: "claude-cli", Provider: provider},
			{ID: "claude-opus-4-6", OwnedBy: "claude-cli", Provider: provider},
			{ID: "claude-haiku-4-5", OwnedBy: "claude-cli", Provider: provider},
		}
	case "grok":
		return []ModelInfo{
			{ID: "grok-4", OwnedBy: "grok-cli", Provider: provider},
			{ID: "grok-3", OwnedBy: "grok-cli", Provider: provider},
		}
	case "agy":
		return []ModelInfo{
			{ID: "default", OwnedBy: "agy-cli", Provider: provider},
		}
	default:
		return []ModelInfo{}
	}
}

func normalizeSandbox(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "danger-full-access", nil
	}
	if _, ok := allowedSandboxes[s]; !ok {
		return "", fmt.Errorf("invalid sandbox mode %q (allowed: read-only, workspace-write, danger-full-access)", raw)
	}
	return s, nil
}

func normalizeReasoningEffort(raw string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(raw))
	if e == "" {
		return "", nil
	}
	if _, ok := allowedReasoningEfforts[e]; !ok {
		return "", fmt.Errorf("invalid reasoning_effort %q (allowed: none, minimal, low, medium, high, xhigh, max)", raw)
	}
	return e, nil
}

func validateCLIModel(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", nil
	}
	if strings.HasPrefix(m, "-") || strings.ContainsAny(m, "\x00\r\n") {
		return "", fmt.Errorf("invalid CLI model identifier %q", raw)
	}
	return m, nil
}

func validateCLIBaseURL(raw string) (string, error) {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return "", nil
	}
	if strings.ContainsAny(u, "\x00\r\n") {
		return "", fmt.Errorf("invalid CLI base_url %q", raw)
	}
	lower := strings.ToLower(u)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", fmt.Errorf("CLI base_url must start with http:// or https://: %q", raw)
	}
	return u, nil
}

func (c *Client) generateViaCLI(ctx context.Context, engine string, req GenerateRequest, onDelta func(StreamDelta)) (*GenerateResult, error) {
	binPath, err := c.resolveEngineBinary(engine, req.Provider)
	if err != nil {
		return nil, err
	}

	model, err := validateCLIModel(req.Model)
	if err != nil {
		return nil, err
	}

	sandbox, err := normalizeSandbox(req.Sandbox)
	if err != nil {
		return nil, err
	}

	effort, err := normalizeReasoningEffort(req.ReasoningEffort)
	if err != nil {
		return nil, err
	}

	baseURL, err := validateCLIBaseURL(req.BaseURL)
	if err != nil {
		return nil, err
	}
	if baseURL == "" && (req.Provider == "openrouter" || req.Provider == "deepseek" || req.Provider == "ollama") {
		baseURL = DefaultBaseURL(req.Provider)
	}
	apiKey := strings.TrimSpace(req.APIKey)

	envOverrides := make(map[string]string)
	if c.ProxyURL != "" {
		envOverrides["HTTP_PROXY"] = c.ProxyURL
		envOverrides["HTTPS_PROXY"] = c.ProxyURL
	}

	codexCustomBaseURL := ""
	switch engine {
	case "codex":
		if baseURL != "" && !strings.EqualFold(baseURL, DefaultBaseURL("openai")) {
			envOverrides["OPENAI_BASE_URL"] = baseURL
			codexCustomBaseURL = baseURL
		}
		if apiKey != "" {
			envOverrides["OPENAI_API_KEY"] = apiKey
			envOverrides["CODEX_API_KEY"] = apiKey
		}
	case "claude":
		if baseURL != "" && !strings.EqualFold(baseURL, DefaultBaseURL("anthropic")) {
			envOverrides["ANTHROPIC_BASE_URL"] = baseURL
		}
		if apiKey != "" {
			envOverrides["ANTHROPIC_API_KEY"] = apiKey
			envOverrides["ANTHROPIC_AUTH_TOKEN"] = apiKey
		}
	case "grok":
		if apiKey != "" {
			envOverrides["XAI_API_KEY"] = apiKey
		}
	}

	childEnv := buildChildEnv(envOverrides)
	workDir := strings.TrimSpace(req.WorkDir)
	req.Sandbox = sandbox
	promptText := formatMessagesForCLI(req)

	switch engine {
	case "codex":
		forceOpenAIProvider := codexCustomBaseURL == "" && req.Provider == "openai" && apiKey != ""
		if req.PassthroughMode && supportsCodexAppServer(binPath) {
			return runCodexAppServerPassthrough(ctx, binPath, workDir, childEnv, apiKey, codexCustomBaseURL, forceOpenAIProvider, model, sandbox, effort, req, onDelta)
		}
		return runCodexCLI(ctx, binPath, workDir, childEnv, apiKey, codexCustomBaseURL, forceOpenAIProvider, model, sandbox, effort, promptText, onDelta)
	case "claude":
		return runClaudeCLI(ctx, binPath, workDir, childEnv, apiKey, model, sandbox, req.ToolChoice == "none", promptText, onDelta)
	case "grok":
		return runGrokCLI(ctx, binPath, workDir, childEnv, apiKey, model, sandbox, effort, promptText, onDelta)
	case "agy":
		return runAgyCLI(ctx, binPath, workDir, childEnv, apiKey, model, sandbox, effort, promptText, onDelta)
	default:
		return nil, fmt.Errorf("unsupported CLI engine %q", engine)
	}
}

func buildChildEnv(overrides map[string]string) []string {
	base := os.Environ()
	merged := make(map[string]string, len(overrides)+3)
	for k, v := range overrides {
		if k != "" {
			merged[k] = v
		}
	}
	if _, hasTmp := merged["TMPDIR"]; !hasTmp {
		curTmp := strings.TrimSpace(envLookupValue(base, "TMPDIR"))
		if curTmp == "" || !isWritableTempDir(curTmp, false) {
			if validTmp := ResolveWritableTempDirForEnv(base); validTmp != "" {
				merged["TMPDIR"] = validTmp
				for _, altKey := range []string{"TMP", "TEMP"} {
					if _, hasAlt := merged[altKey]; !hasAlt {
						if altVal := strings.TrimSpace(envLookupValue(base, altKey)); altVal != "" && !isWritableTempDir(altVal, false) {
							merged[altKey] = validTmp
						}
					}
				}
			}
		}
	}
	if len(merged) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(merged))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, replaced := merged[k]; replaced {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range merged {
		if k == "" {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}

func formatMessagesForCLI(req GenerateRequest) string {
	messages, sandbox := req.Messages, req.Sandbox
	var b strings.Builder
	if req.ResponseToolName != "" {
		if sandbox == "read-only" {
			fmt.Fprintf(&b, "Reply directly as the assistant. Do not modify files or invoke %s via shell.\n\n", req.ResponseToolName)
		} else {
			fmt.Fprintf(&b, "You have access to your built-in CLI tools when needed. Do not invoke %s as a shell command; it is the host's final reply wrapper.\n\n", req.ResponseToolName)
		}
	} else if sandbox == "read-only" {
		b.WriteString("You are acting as the assistant in the conversation below.\n")
		b.WriteString("Reply directly in-character as the assistant. Do NOT modify files or run shell commands. Output only the assistant's reply text without role prefixes.\n\n")
	} else {
		b.WriteString("You are acting as an autonomous coding and control agent with full access to your CLI tools, workspace files, and shell commands when requested.\n")
		b.WriteString("Follow the system instructions and respond directly without adding an \"[Assistant]\" prefix.\n\n")
	}

	// Group leading system blocks (main prompt, World Info, character sheet) before the transcript.
	idx := 0
	var sysBlocks []string
	for idx < len(messages) && (strings.EqualFold(strings.TrimSpace(messages[idx].Role), "system") || strings.EqualFold(strings.TrimSpace(messages[idx].Role), "developer")) {
		c := strings.TrimSpace(messages[idx].Content)
		if c != "" {
			sysBlocks = append(sysBlocks, c)
		}
		idx++
	}

	if len(sysBlocks) > 0 {
		b.WriteString("=== System Instructions & Context ===\n")
		for _, blk := range sysBlocks {
			b.WriteString("[System]\n")
			b.WriteString(blk)
			b.WriteString("\n\n")
		}
	}

	if len(req.Tools) > 0 && req.ResponseToolName == "" && req.ToolChoice != "none" {
		b.WriteString("=== Declared Tools ===\n")
		for _, t := range req.Tools {
			fmt.Fprintf(&b, "%s: %s\n", t.Function.Name, t.Function.Description)
			if t.Function.Parameters != nil {
				params, _ := json.Marshal(t.Function.Parameters)
				fmt.Fprintf(&b, "parameters: %s\n", params)
			}
		}
		if req.ToolChoice == nil || req.ToolChoice == "" || req.ToolChoice == "auto" {
			b.WriteString(`Answer in plain text or, if appropriate, return only {"name":"<declared_fn>","arguments":{...}} matching the function schema.` + "\n")
		}
		if req.ToolChoice != nil {
			choice, _ := json.Marshal(req.ToolChoice)
			fmt.Fprintf(&b, "tool_choice: %s\n", choice)
			if req.ToolChoice == "required" {
				b.WriteString(`You MUST call one declared function. Return only {"name":"<declared_fn>","arguments":{...}} with arguments matching its schema.` + "\n")
			} else if _, named := req.ToolChoice.(map[string]any); named {
				b.WriteString(`Return only {"name":"tool_name","arguments":{...}} with arguments matching the requested tool schema.` + "\n")
			}
		}
	}
	names := map[string]string{}
	b.WriteString("=== Conversation Transcript ===\n")
	for ; idx < len(messages); idx++ {
		m := messages[idx]
		content := strings.TrimSpace(m.Content)
		if content == "" && len(m.ToolCalls) == 0 && m.Role != "tool" && m.Role != "function" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "tool", "function":
			name := m.Name
			if name == "" {
				name = names[m.ToolCallID]
			}
			label := "Tool Result"
			if name != "" {
				label += ": " + name
			}
			if m.ToolCallID != "" {
				label += " (" + m.ToolCallID + ")"
			}
			fmt.Fprintf(&b, "[%s]\n", label)
		case "system", "developer":
			b.WriteString("[System]\n")
		case "assistant", "model":
			b.WriteString("[Assistant]\n")
		default:
			b.WriteString("[User]\n")
		}
		b.WriteString(content)
		for i, c := range m.ToolCalls {
			names[c.ID] = c.Function.Name
			if content != "" || i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "[Tool Call: %s(%s)]", c.Function.Name, c.Function.Arguments)
		}
		b.WriteString("\n\n")
	}

	b.WriteString("=== Next Reply ===\n")
	if req.ResponseToolName != "" {
		fmt.Fprintf(&b, "The host automatically packages your reply into the %s tool's %s argument. Follow all system instructions, formatting and encoding rules above. Output ONLY raw content for %s without JSON wrapping or markdown fences.", req.ResponseToolName, req.ResponseToolField, req.ResponseToolField)
		return b.String()
	}
	b.WriteString("Respond now as [Assistant] (do not include the \"[Assistant]\" label):")
	return b.String()
}

// ---------------------------------------------------------------------------
// Codex CLI engine (codex-cli NDJSON protocol)
// ---------------------------------------------------------------------------

type codexItemPayload struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Text             string `json:"text"`
	Command          string `json:"command"`
	Query            string `json:"query"`
	Tool             string `json:"tool"`
	Name             string `json:"name"`
	Server           string `json:"server"`
	Status           string `json:"status"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
	Changes          []any  `json:"changes"`
}

type codexNDJSONEvent struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
	Item  *codexItemPayload `json:"item"`
	Usage *struct {
		InputTokens       int `json:"input_tokens"`
		CachedInputTokens int `json:"cached_input_tokens"`
		OutputTokens      int `json:"output_tokens"`
	} `json:"usage"`
}

func runCodexCLI(ctx context.Context, binPath, workDir string, env []string, secret, customBaseURL string, forceOpenAIProvider bool, model, sandbox, effort, prompt string, onDelta func(StreamDelta)) (*GenerateResult, error) {
	args := []string{
		"--ask-for-approval", "never",
		"--sandbox", sandbox,
		"--disable", "memories",
	}
	if customBaseURL != "" {
		// Override any default model_provider in ~/.codex/config.toml (e.g. deepseek) so custom
		// OpenAI-compatible endpoints (such as local 127.0.0.1 proxies) are actually targeted while
		// still reading the API key strictly from the child process environment (never argv).
		args = append(args,
			"-c", `model_provider="voidwaifu_custom"`,
			"-c", `model_providers.voidwaifu_custom.name="voidwaifu_custom"`,
			"-c", "model_providers.voidwaifu_custom.base_url="+strconv.Quote(customBaseURL),
			"-c", `model_providers.voidwaifu_custom.wire_api="responses"`,
		)
		if secret != "" {
			args = append(args, "-c", `model_providers.voidwaifu_custom.env_key="OPENAI_API_KEY"`)
		}
	} else if forceOpenAIProvider {
		args = append(args, "-c", `model_provider="openai"`)
	}
	args = append(args, "exec", "--json", "--skip-git-repo-check", "--ephemeral")
	if model != "" {
		args = append(args, "-m", model)
	}
	if effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+effort)
	}
	args = append(args, "-")

	var (
		contentBuf       strings.Builder
		reasoningBuf     strings.Builder
		finishReason     string
		usage            Usage
		streamErr        error
		emittedMsg       = make(map[string]string)
		emittedReasoning = make(map[string]string)
		lastToolSummary  = make(map[string]string)
	)

	waitErr, stderrText := execStreamingCLI(ctx, binPath, workDir, args, env, prompt, func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		var ev codexNDJSONEvent
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			return
		}

		switch ev.Type {
		case "turn.failed", "error":
			msg := strings.TrimSpace(ev.Message)
			if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
				msg = strings.TrimSpace(ev.Error.Message)
			}
			if msg == "" {
				msg = "codex turn failed"
			}
			streamErr = errors.New(redactSecret(msg, secret))

		case "turn.completed":
			finishReason = "stop"
			if ev.Usage != nil {
				usage = Usage{
					PromptTokens:     ev.Usage.InputTokens,
					CompletionTokens: ev.Usage.OutputTokens,
					TotalTokens:      ev.Usage.InputTokens + ev.Usage.OutputTokens,
				}
			}
			if onDelta != nil {
				uCopy := usage
				onDelta(StreamDelta{
					FinishReason: finishReason,
					Usage:        &uCopy,
				})
			}

		case "item.started", "item.updated", "item.completed":
			if ev.Item == nil {
				return
			}
			itemKey := ev.Item.ID
			if itemKey == "" {
				itemKey = ev.Item.Type
			}

			switch ev.Item.Type {
			case "reasoning":
				_, seen := emittedReasoning[itemKey]
				delta := computeIncrementalDelta(emittedReasoning[itemKey], ev.Item.Text)
				if delta != "" {
					emittedReasoning[itemKey] = ev.Item.Text
					if !seen && reasoningBuf.Len() > 0 && !strings.HasSuffix(reasoningBuf.String(), "\n") {
						delta = "\n\n" + delta
					}
					reasoningBuf.WriteString(delta)
					if onDelta != nil {
						onDelta(StreamDelta{Reasoning: delta})
					}
				}

			case "agent_message":
				_, seen := emittedMsg[itemKey]
				delta := computeIncrementalDelta(emittedMsg[itemKey], ev.Item.Text)
				if delta != "" {
					emittedMsg[itemKey] = ev.Item.Text
					if !seen && contentBuf.Len() > 0 && !strings.HasSuffix(contentBuf.String(), "\n") {
						delta = "\n\n" + delta
					}
					contentBuf.WriteString(delta)
					if onDelta != nil {
						onDelta(StreamDelta{Content: delta})
					}
				}

			case "command_execution", "web_search", "mcp_tool_call", "file_change":
				summary := formatCodexToolEvent(ev.Type, ev.Item)
				if summary != "" && lastToolSummary[itemKey] != summary {
					lastToolSummary[itemKey] = summary
					if onDelta != nil {
						onDelta(StreamDelta{ToolEvent: summary})
					}
				}
			}
		}
	})

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if streamErr != nil {
		return nil, fmt.Errorf("codex: %w", streamErr)
	}
	if waitErr != nil {
		return nil, formatCLIExitError("codex", waitErr, stderrText, secret)
	}

	if finishReason == "" {
		finishReason = "stop"
	}
	return &GenerateResult{
		Content:      contentBuf.String(),
		Reasoning:    reasoningBuf.String(),
		FinishReason: finishReason,
		Model:        model,
		RoutedVia:    "codex",
		Usage:        usage,
	}, nil
}

func formatCodexToolEvent(eventType string, item *codexItemPayload) string {
	if item == nil {
		return ""
	}
	phase := strings.TrimPrefix(eventType, "item.")
	if item.Status != "" {
		phase = item.Status
	}

	switch item.Type {
	case "command_execution":
		detail := strings.TrimSpace(item.Command)
		if len(detail) > 160 {
			detail = detail[:160] + "..."
		}
		if item.ExitCode != nil {
			return fmt.Sprintf("command_execution [%s, exit=%d]: %s", phase, *item.ExitCode, detail)
		}
		return fmt.Sprintf("command_execution [%s]: %s", phase, detail)
	case "web_search":
		detail := strings.TrimSpace(item.Query)
		if detail == "" {
			detail = strings.TrimSpace(item.Text)
		}
		return fmt.Sprintf("web_search [%s]: %s", phase, detail)
	case "mcp_tool_call":
		toolName := strings.TrimSpace(item.Tool)
		if toolName == "" {
			toolName = strings.TrimSpace(item.Name)
		}
		if item.Server != "" && toolName != "" {
			toolName = item.Server + "/" + toolName
		}
		return fmt.Sprintf("mcp_tool_call [%s]: %s", phase, toolName)
	case "file_change":
		return fmt.Sprintf("file_change [%s]: %d file(s)", phase, len(item.Changes))
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// Claude Code CLI engine
// ---------------------------------------------------------------------------

type claudeStreamEvent struct {
	Type    string `json:"type"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
	Message *struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			Name     string `json:"name"`
		} `json:"content"`
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
	Event *struct {
		Type  string `json:"type"`
		Delta *struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	} `json:"event"`
	Usage *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func runClaudeCLI(ctx context.Context, binPath, workDir string, env []string, secret, model, sandbox string, disableTools bool, prompt string, onDelta func(StreamDelta)) (*GenerateResult, error) {
	args := []string{"-p", "-", "--output-format", "stream-json", "--verbose"}
	if disableTools {
		args = append(args, "--tools", "")
	} else if sandbox != "read-only" {
		args = append(args, "--dangerously-skip-permissions")
	}
	if model != "" {
		args = append(args, "--model", model)
	}

	var (
		contentBuf   strings.Builder
		reasoningBuf strings.Builder
		resolvedMod  = model
		usage        Usage
		streamErr    error
		sawStreamEv  bool
		emittedMsg   = make(map[string]string)
		emittedThink = make(map[string]string)
	)

	waitErr, stderrText := execStreamingCLI(ctx, binPath, workDir, args, env, prompt, func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		var ev claudeStreamEvent
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			return
		}

		switch ev.Type {
		case "stream_event":
			if ev.Event == nil || ev.Event.Delta == nil {
				return
			}
			switch ev.Event.Delta.Type {
			case "text_delta":
				if ev.Event.Delta.Text != "" {
					sawStreamEv = true
					contentBuf.WriteString(ev.Event.Delta.Text)
					if onDelta != nil {
						onDelta(StreamDelta{Content: ev.Event.Delta.Text})
					}
				}
			case "thinking_delta":
				if ev.Event.Delta.Thinking != "" {
					sawStreamEv = true
					reasoningBuf.WriteString(ev.Event.Delta.Thinking)
					if onDelta != nil {
						onDelta(StreamDelta{Reasoning: ev.Event.Delta.Thinking})
					}
				}
			}

		case "assistant":
			if ev.Message == nil {
				return
			}
			if ev.Message.Model != "" {
				resolvedMod = ev.Message.Model
			}
			if ev.Message.Usage != nil {
				usage.PromptTokens = ev.Message.Usage.InputTokens
				usage.CompletionTokens = ev.Message.Usage.OutputTokens
				usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			}
			if sawStreamEv {
				return
			}
			msgKey := ev.Message.ID
			if msgKey == "" {
				msgKey = "assistant"
			}
			var fullText, fullThink strings.Builder
			for _, blk := range ev.Message.Content {
				switch blk.Type {
				case "text":
					fullText.WriteString(blk.Text)
				case "thinking":
					fullThink.WriteString(blk.Thinking)
				case "tool_use":
					if onDelta != nil && blk.Name != "" {
						onDelta(StreamDelta{ToolEvent: "tool_use: " + blk.Name})
					}
				}
			}
			if dThink := computeIncrementalDelta(emittedThink[msgKey], fullThink.String()); dThink != "" {
				emittedThink[msgKey] = fullThink.String()
				reasoningBuf.WriteString(dThink)
				if onDelta != nil {
					onDelta(StreamDelta{Reasoning: dThink})
				}
			}
			if dText := computeIncrementalDelta(emittedMsg[msgKey], fullText.String()); dText != "" {
				emittedMsg[msgKey] = fullText.String()
				contentBuf.WriteString(dText)
				if onDelta != nil {
					onDelta(StreamDelta{Content: dText})
				}
			}

		case "result":
			if ev.Usage != nil {
				usage.PromptTokens = ev.Usage.InputTokens
				usage.CompletionTokens = ev.Usage.OutputTokens
				usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			}
			if ev.IsError {
				msg := strings.TrimSpace(ev.Result)
				if msg == "" {
					msg = "claude CLI returned error result"
				}
				streamErr = errors.New(redactSecret(msg, secret))
				return
			}
			if contentBuf.Len() == 0 && ev.Result != "" {
				contentBuf.WriteString(ev.Result)
				if onDelta != nil {
					onDelta(StreamDelta{Content: ev.Result})
				}
			}
			if onDelta != nil {
				uCopy := usage
				onDelta(StreamDelta{FinishReason: "stop", Usage: &uCopy})
			}
		}
	})

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if streamErr != nil {
		return nil, fmt.Errorf("claude: %w", streamErr)
	}
	if waitErr != nil {
		return nil, formatCLIExitError("claude", waitErr, stderrText, secret)
	}

	return &GenerateResult{
		Content:      contentBuf.String(),
		Reasoning:    reasoningBuf.String(),
		FinishReason: "stop",
		Model:        resolvedMod,
		RoutedVia:    "claude",
		Usage:        usage,
	}, nil
}

// ---------------------------------------------------------------------------
// Grok CLI engine
// ---------------------------------------------------------------------------

type grokStreamEvent struct {
	Type             string          `json:"type"`
	Content          string          `json:"content"`
	Text             string          `json:"text"`
	Reasoning        string          `json:"reasoning"`
	ReasoningContent string          `json:"reasoning_content"`
	Model            string          `json:"model"`
	Error            any             `json:"error"`
	Message          json.RawMessage `json:"message"`
	Delta            *struct {
		Content          string `json:"content"`
		Text             string `json:"text"`
		Reasoning        string `json:"reasoning"`
		ReasoningContent string `json:"reasoning_content"`
	} `json:"delta"`
	Item *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage *Usage `json:"usage"`
}

func runGrokCLI(ctx context.Context, binPath, workDir string, env []string, secret, model, sandbox, effort, prompt string, onDelta func(StreamDelta)) (*GenerateResult, error) {
	args := []string{
		"-p",
		"--output-format", "streaming-json",
		"--no-memory",
		"--include-partial-messages",
	}
	if sandbox != "read-only" {
		args = append(args, "--always-approve")
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--reasoning-effort", effort)
	}

	var (
		contentBuf   strings.Builder
		reasoningBuf strings.Builder
		resolvedMod  = model
		usage        Usage
		streamErr    error
		thinkParser  thinkStreamParser
	)

	waitErr, stderrText := execStreamingCLI(ctx, binPath, workDir, args, env, prompt, func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		var ev grokStreamEvent
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			cPart, rPart := thinkParser.Feed(line)
			if cPart != "" {
				contentBuf.WriteString(cPart)
			}
			if rPart != "" {
				reasoningBuf.WriteString(rPart)
			}
			if onDelta != nil && (cPart != "" || rPart != "") {
				onDelta(StreamDelta{Content: cPart, Reasoning: rPart})
			}
			return
		}

		if ev.Model != "" {
			resolvedMod = ev.Model
		}
		if ev.Usage != nil {
			usage = *ev.Usage
		}
		if ev.Type == "error" || ev.Error != nil {
			msg := ""
			if ev.Error != nil {
				msg = strings.TrimSpace(fmt.Sprintf("%v", ev.Error))
			}
			if msg == "" && len(ev.Message) > 0 {
				var errStr string
				if json.Unmarshal(ev.Message, &errStr) == nil && strings.TrimSpace(errStr) != "" {
					msg = strings.TrimSpace(errStr)
				}
			}
			if msg == "" {
				msg = "grok CLI returned error event"
			}
			streamErr = errors.New(redactSecret(msg, secret))
			return
		}

		var dContent, dReasoning string
		if ev.Delta != nil {
			dContent = ev.Delta.Content
			if dContent == "" {
				dContent = ev.Delta.Text
			}
			dReasoning = ev.Delta.ReasoningContent
			if dReasoning == "" {
				dReasoning = ev.Delta.Reasoning
			}
		} else {
			dContent = ev.Content
			if dContent == "" {
				dContent = ev.Text
			}
			if dContent == "" && len(ev.Message) > 0 {
				var msgObj struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}
				if json.Unmarshal(ev.Message, &msgObj) == nil && (msgObj.Role == "" || msgObj.Role == "assistant") {
					dContent = msgObj.Content
				}
			}
			if dContent == "" && ev.Item != nil && ev.Item.Text != "" {
				if ev.Item.Type == "reasoning" {
					dReasoning = ev.Item.Text
				} else {
					dContent = ev.Item.Text
				}
			}
			if dReasoning == "" {
				dReasoning = ev.ReasoningContent
			}
			if dReasoning == "" {
				dReasoning = ev.Reasoning
			}
		}

		if dContent != "" {
			cPart, rPart := thinkParser.Feed(dContent)
			dContent = cPart
			dReasoning += rPart
		}

		if dContent != "" {
			contentBuf.WriteString(dContent)
		}
		if dReasoning != "" {
			reasoningBuf.WriteString(dReasoning)
		}
		if onDelta != nil && (dContent != "" || dReasoning != "") {
			onDelta(StreamDelta{
				Content:   dContent,
				Reasoning: dReasoning,
			})
		}
	})

	if cRem, rRem := thinkParser.Flush(); cRem != "" || rRem != "" {
		contentBuf.WriteString(cRem)
		reasoningBuf.WriteString(rRem)
		if onDelta != nil {
			onDelta(StreamDelta{Content: cRem, Reasoning: rRem})
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if streamErr != nil {
		return nil, fmt.Errorf("grok: %w", streamErr)
	}
	if waitErr != nil {
		return nil, formatCLIExitError("grok", waitErr, stderrText, secret)
	}

	if onDelta != nil && (usage.TotalTokens > 0 || usage.PromptTokens > 0 || usage.CompletionTokens > 0) {
		uCopy := usage
		onDelta(StreamDelta{FinishReason: "stop", Usage: &uCopy})
	}

	return &GenerateResult{
		Content:      contentBuf.String(),
		Reasoning:    reasoningBuf.String(),
		FinishReason: "stop",
		Model:        resolvedMod,
		RoutedVia:    "grok",
		Usage:        usage,
	}, nil
}

// ---------------------------------------------------------------------------
// Antigravity CLI engine (agy --input-format stream-json --output-format stream-json)
// ---------------------------------------------------------------------------

type agyStreamEvent struct {
	Event      string `json:"event"`
	Type       string `json:"type"`
	Message    string `json:"message"`
	Error      string `json:"error"`
	StepUpdate *struct {
		StepIndex int    `json:"step_index"`
		State     string `json:"state"`
		StepType  string `json:"step_type"`
		TextDelta string `json:"text_delta"`
		ToolName  string `json:"tool_name"`
		ToolInfo  *struct {
			Parameters map[string]any `json:"parameters"`
		} `json:"tool_info"`
		Usage *struct {
			InputTokens     int `json:"input_tokens"`
			OutputTokens    int `json:"output_tokens"`
			ThinkingTokens  int `json:"thinking_tokens"`
			CacheReadTokens int `json:"cache_read_tokens"`
			TotalTokens     int `json:"total_tokens"`
		} `json:"usage"`
	} `json:"step_update"`
	Result *struct {
		Status   string `json:"status"`
		Response string `json:"response"`
		Error    string `json:"error"`
		Usage    *struct {
			InputTokens     int `json:"input_tokens"`
			OutputTokens    int `json:"output_tokens"`
			ThinkingTokens  int `json:"thinking_tokens"`
			CacheReadTokens int `json:"cache_read_tokens"`
			TotalTokens     int `json:"total_tokens"`
		} `json:"usage"`
	} `json:"result"`
}

func formatAgyToolEvent(toolName string, params map[string]any) string {
	name := strings.TrimSpace(toolName)
	lowerName := strings.ToLower(name)
	if name == "" {
		name = "tool"
	}
	if len(params) > 0 {
		for _, k := range []string{"CommandLine", "command", "cmd"} {
			if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
				return "command: " + truncateForToolEvent(strings.TrimSpace(v), 180)
			}
		}
		for _, k := range []string{"Path", "TargetFile", "AbsolutePath", "path", "file"} {
			if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
				isWrite := strings.Contains(lowerName, "write") ||
					strings.Contains(lowerName, "replace") ||
					strings.Contains(lowerName, "edit") ||
					strings.Contains(lowerName, "patch")
				if isWrite {
					return "file_change: " + truncateForToolEvent(strings.TrimSpace(v), 180)
				}
				return "read: " + truncateForToolEvent(strings.TrimSpace(v), 180)
			}
		}
		for _, k := range []string{"Query", "query", "SearchPath", "Url", "url"} {
			if v, ok := params[k].(string); ok && strings.TrimSpace(v) != "" {
				return name + ": " + truncateForToolEvent(strings.TrimSpace(v), 180)
			}
		}
		if raw, err := json.Marshal(params); err == nil && len(raw) > 2 {
			return name + ": " + truncateForToolEvent(string(raw), 160)
		}
	}
	return "tool: " + name
}

func truncateForToolEvent(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func runAgyCLI(ctx context.Context, binPath, workDir string, env []string, secret, model, sandbox, effort, prompt string, onDelta func(StreamDelta)) (*GenerateResult, error) {
	args := []string{
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--disable-slash-commands",
	}
	if sandbox == "read-only" {
		args = append(args, "--sandbox")
	} else {
		args = append(args, "--dangerously-skip-permissions")
	}
	cleanModel := strings.TrimSpace(model)
	if cleanModel != "" && !strings.EqualFold(cleanModel, "default") {
		args = append(args, "--model", cleanModel)
	}
	cleanEffort := strings.ToLower(strings.TrimSpace(effort))
	hasModelTier := strings.HasSuffix(strings.ToLower(cleanModel), "-low") ||
		strings.HasSuffix(strings.ToLower(cleanModel), "-medium") ||
		strings.HasSuffix(strings.ToLower(cleanModel), "-high")
	if !hasModelTier && cleanEffort != "" {
		switch cleanEffort {
		case "none", "low", "medium", "high", "xhigh", "max":
			args = append(args, "--effort", cleanEffort)
		}
	}

	inputEnvelope, err := json.Marshal(map[string]any{
		"event": "user",
		"message": map[string]any{
			"content": prompt,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("agy: marshal prompt: %w", err)
	}
	stdinPayload := string(inputEnvelope) + "\n"

	var (
		contentBuf   strings.Builder
		reasoningBuf strings.Builder
		thinkParser  thinkStreamParser
		usage        Usage
		streamErr    error
		hasStreamed  bool
		lastStepIdx  = -1
		seenTools    = make(map[int]struct{})
	)

	waitErr, stderrText := execStreamingCLI(ctx, binPath, workDir, args, env, stdinPayload, func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		var ev agyStreamEvent
		if jsonErr := json.Unmarshal([]byte(trimmed), &ev); jsonErr != nil || (ev.Event == "" && ev.Type == "") {
			// Plain-text fallback for lightweight custom/mock agy wrappers
			cPart, rPart := thinkParser.Feed(line)
			if cPart != "" {
				hasStreamed = true
				contentBuf.WriteString(cPart)
			}
			if rPart != "" {
				reasoningBuf.WriteString(rPart)
			}
			if onDelta != nil && (cPart != "" || rPart != "") {
				onDelta(StreamDelta{Content: cPart, Reasoning: rPart})
			}
			return
		}

		evType := ev.Event
		if evType == "" {
			evType = ev.Type
		}

		switch evType {
		case "error":
			msg := strings.TrimSpace(ev.Message)
			if msg == "" {
				msg = strings.TrimSpace(ev.Error)
			}
			if msg == "" {
				msg = "agy CLI returned error event"
			}
			streamErr = errors.New(redactSecret(msg, secret))

		case "step_update":
			st := ev.StepUpdate
			if st == nil {
				return
			}
			if st.StepType == "agent_response" {
				if st.Usage != nil {
					if st.Usage.InputTokens > 0 {
						usage.PromptTokens = st.Usage.InputTokens + st.Usage.CacheReadTokens
					}
					if st.Usage.OutputTokens > 0 && st.StepIndex != lastStepIdx {
						lastStepIdx = st.StepIndex
						usage.CompletionTokens += st.Usage.OutputTokens
					}
					if st.Usage.TotalTokens > 0 {
						usage.TotalTokens = st.Usage.TotalTokens
					}
				}
				if st.TextDelta != "" {
					cPart, rPart := thinkParser.Feed(st.TextDelta)
					if cPart != "" {
						hasStreamed = true
						contentBuf.WriteString(cPart)
					}
					if rPart != "" {
						reasoningBuf.WriteString(rPart)
					}
					if onDelta != nil && (cPart != "" || rPart != "") {
						onDelta(StreamDelta{Content: cPart, Reasoning: rPart})
					}
				}
			} else if st.StepType == "tool" && strings.EqualFold(st.State, "ACTIVE") {
				if _, dup := seenTools[st.StepIndex]; !dup {
					seenTools[st.StepIndex] = struct{}{}
					var params map[string]any
					if st.ToolInfo != nil {
						params = st.ToolInfo.Parameters
					}
					toolEv := formatAgyToolEvent(st.ToolName, params)
					if onDelta != nil && toolEv != "" {
						onDelta(StreamDelta{ToolEvent: toolEv})
					}
				}
			}

		case "result":
			if ev.Result == nil {
				return
			}
			if ev.Result.Usage != nil {
				if ev.Result.Usage.InputTokens > 0 {
					usage.PromptTokens = ev.Result.Usage.InputTokens + ev.Result.Usage.CacheReadTokens
				}
				if ev.Result.Usage.OutputTokens > 0 {
					usage.CompletionTokens = ev.Result.Usage.OutputTokens
				}
				if ev.Result.Usage.TotalTokens > 0 {
					usage.TotalTokens = ev.Result.Usage.TotalTokens
				}
			}
			respText := ev.Result.Response
			errText := strings.TrimSpace(ev.Result.Error)
			hasOutput := strings.TrimSpace(respText) != "" || hasStreamed
			if !hasOutput && (errText != "" || strings.EqualFold(ev.Result.Status, "ERROR")) {
				if errText == "" {
					errText = "agy CLI returned error result"
				}
				streamErr = errors.New(redactSecret(errText, secret))
				return
			}
			if !hasStreamed && respText != "" {
				cPart, rPart := thinkParser.Feed(respText)
				if cPart != "" {
					hasStreamed = true
					contentBuf.WriteString(cPart)
				}
				if rPart != "" {
					reasoningBuf.WriteString(rPart)
				}
				if onDelta != nil && (cPart != "" || rPart != "") {
					onDelta(StreamDelta{Content: cPart, Reasoning: rPart})
				}
			}
			if onDelta != nil {
				uCopy := usage
				onDelta(StreamDelta{FinishReason: "stop", Usage: &uCopy})
			}
		}
	})

	if cRem, rRem := thinkParser.Flush(); cRem != "" || rRem != "" {
		contentBuf.WriteString(cRem)
		reasoningBuf.WriteString(rRem)
		if onDelta != nil {
			onDelta(StreamDelta{Content: cRem, Reasoning: rRem})
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if streamErr != nil {
		return nil, fmt.Errorf("agy: %w", streamErr)
	}
	if waitErr != nil {
		return nil, formatCLIExitError("agy", waitErr, stderrText, secret)
	}

	if usage.TotalTokens == 0 && (usage.PromptTokens > 0 || usage.CompletionTokens > 0) {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if cleanModel == "" {
		cleanModel = "default"
	}
	return &GenerateResult{
		Content:      strings.TrimRight(contentBuf.String(), "\r\n"),
		Reasoning:    reasoningBuf.String(),
		FinishReason: "stop",
		Model:        cleanModel,
		RoutedVia:    "agy",
		Usage:        usage,
	}, nil
}

// ---------------------------------------------------------------------------
// Shared streaming subprocess runner & inline <think>...</think> parser
// ---------------------------------------------------------------------------

type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// execStreamingCLI spawns an allow-listed binary directly (never via a shell), feeds prompt via stdin,
// streams stdout lines to onLine in real time, and returns the Wait error plus bounded stderr.
func execStreamingCLI(ctx context.Context, binPath, workDir string, args, env []string, prompt string, onLine func(line string)) (error, string) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = env
	cmd.Stdin = strings.NewReader(prompt)

	stderrBuf := &boundedBuffer{max: 16 * 1024}
	cmd.Stderr = stderrBuf

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err), ""
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", binPath, err), ""
	}

	br := bufio.NewReaderSize(stdoutPipe, 64*1024)
	for {
		line, readErr := br.ReadString('\n')
		if len(line) > 0 && onLine != nil {
			onLine(line)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			break
		}
	}

	waitErr := cmd.Wait()
	return waitErr, strings.TrimSpace(stderrBuf.String())
}

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

// thinkStreamParser splits inline <think>...</think> reasoning blocks out of streamed content deltas.
type thinkStreamParser struct {
	inThink bool
	pending string
}

func (p *thinkStreamParser) Feed(chunk string) (contentOut string, reasoningOut string) {
	if chunk == "" {
		return "", ""
	}
	p.pending += chunk

	var cBuf, rBuf strings.Builder
	for len(p.pending) > 0 {
		if !p.inThink {
			if idx := strings.Index(p.pending, thinkOpenTag); idx >= 0 {
				if idx > 0 {
					cBuf.WriteString(p.pending[:idx])
				}
				p.pending = p.pending[idx+len(thinkOpenTag):]
				p.inThink = true
				continue
			}
			hold := partialTagSuffixLen(p.pending, thinkOpenTag)
			emitLen := len(p.pending) - hold
			if emitLen > 0 {
				cBuf.WriteString(p.pending[:emitLen])
			}
			p.pending = p.pending[emitLen:]
			break
		}

		if idx := strings.Index(p.pending, thinkCloseTag); idx >= 0 {
			if idx > 0 {
				rBuf.WriteString(p.pending[:idx])
			}
			p.pending = p.pending[idx+len(thinkCloseTag):]
			p.inThink = false
			continue
		}
		hold := partialTagSuffixLen(p.pending, thinkCloseTag)
		emitLen := len(p.pending) - hold
		if emitLen > 0 {
			rBuf.WriteString(p.pending[:emitLen])
		}
		p.pending = p.pending[emitLen:]
		break
	}

	return cBuf.String(), rBuf.String()
}

func (p *thinkStreamParser) Flush() (contentOut string, reasoningOut string) {
	if p.pending == "" {
		return "", ""
	}
	rem := p.pending
	p.pending = ""
	if p.inThink {
		return "", rem
	}
	return rem, ""
}

func partialTagSuffixLen(s, tag string) int {
	maxCheck := len(tag) - 1
	if len(s) < maxCheck {
		maxCheck = len(s)
	}
	for n := maxCheck; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

func computeIncrementalDelta(prev, full string) string {
	if full == "" {
		return ""
	}
	if prev == "" {
		return full
	}
	if strings.HasPrefix(full, prev) {
		return full[len(prev):]
	}
	if len(full) > len(prev) {
		return full[len(prev):]
	}
	return ""
}

func redactSecret(s, secret string) string {
	if s == "" || secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[REDACTED]")
}

func formatCLIExitError(engine string, waitErr error, stderrText, secret string) error {
	cleanErr := redactSecret(stderrText, secret)
	if cleanErr != "" {
		if len(cleanErr) > 512 {
			cleanErr = cleanErr[:512] + "..."
		}
		return fmt.Errorf("%s failed (%v): %s", engine, waitErr, cleanErr)
	}
	return fmt.Errorf("%s failed: %w", engine, waitErr)
}
