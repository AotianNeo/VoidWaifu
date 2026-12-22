package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type codexAppServerProbeEntry struct {
	modTimeUnixNano int64
	size            int64
	supported       bool
}

var codexAppServerProbeCache sync.Map

// supportsCodexAppServer checks (with mtime+size caching) whether binPath is a real codex-cli
// binary supporting `codex app-server --listen stdio://`, as opposed to a test shell stub.
func supportsCodexAppServer(binPath string) bool {
	cleanPath := strings.TrimSpace(binPath)
	if cleanPath == "" {
		return false
	}
	st, err := os.Stat(cleanPath)
	if err != nil {
		return false
	}
	if cached, ok := codexAppServerProbeCache.Load(cleanPath); ok {
		entry := cached.(codexAppServerProbeEntry)
		if entry.modTimeUnixNano == st.ModTime().UnixNano() && entry.size == st.Size() {
			return entry.supported
		}
	}

	// Avoid executing lightweight test stub scripts (which may record every invocation or read stdin)
	// when probing whether binPath is a real codex-cli binary/wrapper.
	if st.Size() < 65536 {
		head, rErr := os.ReadFile(cleanPath)
		if rErr == nil && bytes.HasPrefix(head, []byte("#!")) &&
			!bytes.Contains(head, []byte("@openai/codex")) &&
			!bytes.Contains(head, []byte("codex.js")) &&
			!bytes.Contains(head, []byte("app-server")) {
			codexAppServerProbeCache.Store(cleanPath, codexAppServerProbeEntry{
				modTimeUnixNano: st.ModTime().UnixNano(),
				size:            st.Size(),
				supported:       false,
			})
			return false
		}
	}

	probeCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, cleanPath, "app-server", "--help")
	cmd.Stdin = strings.NewReader("")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	runErr := cmd.Run()
	text := out.String()
	supported := runErr == nil && strings.Contains(text, "--listen") && strings.Contains(text, "app-server")

	codexAppServerProbeCache.Store(cleanPath, codexAppServerProbeEntry{
		modTimeUnixNano: st.ModTime().UnixNano(),
		size:            st.Size(),
		supported:       supported,
	})
	return supported
}

func randomUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UnixNano()
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", now&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

func envLookupValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return env[i][len(prefix):]
		}
	}
	return ""
}

func replaceEnvValues(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, exists := overrides[k]; exists {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if k != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func buildCodexRolloutContentItems(msg Message, isAssistant bool) []map[string]any {
	textType := "input_text"
	if isAssistant {
		textType = "output_text"
	}
	if len(msg.ContentParts) > 0 {
		items := make([]map[string]any, 0, len(msg.ContentParts))
		for _, p := range msg.ContentParts {
			switch p.Type {
			case "image_url":
				if !isAssistant && strings.TrimSpace(p.ImageURL) != "" {
					items = append(items, map[string]any{
						"type":      "input_image",
						"image_url": p.ImageURL,
					})
				}
			default:
				if p.Text != "" {
					items = append(items, map[string]any{
						"type": textType,
						"text": p.Text,
					})
				}
			}
		}
		if len(items) > 0 {
			return items
		}
	}
	if msg.Content == "" {
		return nil
	}
	return []map[string]any{
		{
			"type": textType,
			"text": msg.Content,
		},
	}
}

// runCodexAppServerPassthrough executes a multi-role chat completion strictly via the local
// `codex app-server --listen stdio://` CLI subprocess with an isolated temporary CODEX_HOME.
// This preserves exact multi-role user/assistant/developer/function_call/function_call_output
// message topology, top-level function tool definitions (such as SillyTavern & Twintail
// `read_turn_input` and `submit_story_output`), AND Codex's native built-in tools
// (`exec_command`, `write_stdin`, `web_search`, `view_image`, `image_generation`, `agents`)
// with zero coding-agent refusal prompt or skill pollution and zero direct upstream HTTP calls.
func runCodexAppServerPassthrough(
	ctx context.Context,
	binPath string,
	requestedWorkDir string,
	baseEnv []string,
	secret string,
	customBaseURL string,
	forceOpenAIProvider bool,
	model string,
	sandbox string,
	effort string,
	req GenerateRequest,
	onDelta func(StreamDelta),
) (*GenerateResult, error) {
	tmpBase := ResolveWritableTempDirForEnv(baseEnv)
	tmpRoot, err := os.MkdirTemp(tmpBase, "vw-codex-st-*")
	if err != nil {
		return nil, fmt.Errorf("codex passthrough temp dir: %w", err)
	}
	defer os.RemoveAll(tmpRoot)

	realRoot := tmpRoot
	if resolved, rErr := filepath.EvalSymlinks(tmpRoot); rErr == nil && resolved != "" {
		realRoot = resolved
	}

	codexHome := filepath.Join(realRoot, "codex_home")
	fakeHome := filepath.Join(realRoot, "home")
	fallbackWorkDir := filepath.Join(realRoot, "work")
	for _, dir := range []string{codexHome, fakeHome, fallbackWorkDir} {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return nil, fmt.Errorf("codex passthrough mkdir: %w", mkErr)
		}
	}

	workDir := strings.TrimSpace(requestedWorkDir)
	if workDir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil && strings.TrimSpace(wd) != "" {
			workDir = wd
		}
	}
	if workDir != "" {
		if st, sErr := os.Stat(workDir); sErr == nil && st.IsDir() {
			if resolvedWD, rErr := filepath.EvalSymlinks(workDir); rErr == nil && resolvedWD != "" {
				workDir = resolvedWD
			}
		} else {
			workDir = ""
		}
	}
	if workDir == "" {
		workDir = fallbackWorkDir
	}

	if sandbox == "" {
		sandbox = "danger-full-access"
	}
	enableBuiltInTools := req.ToolChoice != "none"

	// Place an empty regular file at $CODEX_HOME/skills so Codex cannot unpack built-in .system skills.
	if wErr := os.WriteFile(filepath.Join(codexHome, "skills"), nil, 0o600); wErr != nil {
		return nil, fmt.Errorf("codex passthrough skills guard: %w", wErr)
	}

	// Preserve direct `codex login` credentials when no explicit API key override is supplied.
	realHome := envLookupValue(baseEnv, "HOME")
	origCodexHome := envLookupValue(baseEnv, "CODEX_HOME")
	if origCodexHome == "" && realHome != "" {
		origCodexHome = filepath.Join(realHome, ".codex")
	}
	if secret == "" && origCodexHome != "" {
		authSrc := filepath.Join(origCodexHome, "auth.json")
		if authBytes, aErr := os.ReadFile(authSrc); aErr == nil && len(authBytes) > 0 {
			_ = os.WriteFile(filepath.Join(codexHome, "auth.json"), authBytes, 0o600)
		}
	}

	// Harmonize Twintail's single-call carrier prompts when built-in tools are active so the model
	// can invoke built-in tools (exec_command, web_search, view_image, agents) first and then
	// deliver the final user-facing reply via the carrier tool (submit_story_output / transam_content).
	messages := req.Messages
	if enableBuiltInTools && req.ResponseToolName != "" {
		messages = adaptMessagesForBuiltInAndCarrierTools(req.Messages, req.ResponseToolName, req.ResponseToolField)
	}

	// Split leading system/developer messages into model_instructions_file; if none exist (e.g.
	// Twintail demoted all system messages to user messages), write a single zero-width space
	// so Codex skips its 17KB default coding-agent prompt without adding visible English instructions.
	idx := 0
	var leadInstructions []string
	for idx < len(messages) {
		r := strings.ToLower(strings.TrimSpace(messages[idx].Role))
		if r != "system" && r != "developer" {
			break
		}
		if strings.TrimSpace(messages[idx].Content) != "" {
			leadInstructions = append(leadInstructions, messages[idx].Content)
		}
		idx++
	}

	instructionsBody := "\u200b"
	if len(leadInstructions) > 0 {
		instructionsBody = strings.Join(leadInstructions, "\n\n")
	}
	instrPath := filepath.Join(codexHome, "instructions.md")
	if wErr := os.WriteFile(instrPath, []byte(instructionsBody), 0o600); wErr != nil {
		return nil, fmt.Errorf("codex passthrough instructions: %w", wErr)
	}

	// Build top-level dynamic_tools from declared OpenAI tools (plus any synthetic history tool calls).
	dynamicTools := make([]map[string]any, 0, len(req.Tools)+1)
	seenToolNames := make(map[string]bool, len(req.Tools)+2)
	if req.ToolChoice != "none" {
		for _, t := range req.Tools {
			name := strings.TrimSpace(t.Function.Name)
			if name == "" || seenToolNames[name] {
				continue
			}
			seenToolNames[name] = true
			desc := t.Function.Description
			if desc == "" {
				desc = name
			}
			if enableBuiltInTools && req.ResponseToolName != "" && name == req.ResponseToolName {
				field := req.ResponseToolField
				if field == "" {
					field = "response"
				}
				desc = fmt.Sprintf(
					"Emit the final user-facing reply inside this tool (%s) once any needed built-in or external tool calls (such as exec_command, write_stdin, web_search, view_image, or agents) are done. Put the complete answer in %s and do not output plain assistant text outside tool calls.",
					name, field,
				)
			}
			schema := t.Function.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			dynamicTools = append(dynamicTools, map[string]any{
				"type":        "function",
				"name":        name,
				"description": desc,
				"inputSchema": schema,
			})
		}
	}
	for _, m := range messages[idx:] {
		for _, tc := range m.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if name != "" && !seenToolNames[name] {
				seenToolNames[name] = true
				dynamicTools = append(dynamicTools, map[string]any{
					"type":        "function",
					"name":        name,
					"description": name,
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				})
			}
		}
	}

	// Build synthetic multi-role rollout JSONL preserving exact roles, multimodal parts, and tool calls.
	threadID := randomUUIDv4()
	nowUTC := time.Now().UTC()
	ts := nowUTC.Format("2006-01-02T15:04:05.000Z")
	sessDir := filepath.Join(codexHome, "sessions", nowUTC.Format("2006"), nowUTC.Format("01"), nowUTC.Format("02"))
	if mkErr := os.MkdirAll(sessDir, 0o700); mkErr != nil {
		return nil, fmt.Errorf("codex passthrough session dir: %w", mkErr)
	}
	rolloutPath := filepath.Join(sessDir, fmt.Sprintf("rollout-%s-%s.jsonl", nowUTC.Format("2006-01-02T15-04-05"), threadID))

	var rolloutBuf bytes.Buffer
	writeRolloutLine := func(entryType string, payload map[string]any) error {
		b, mErr := json.Marshal(map[string]any{
			"timestamp": ts,
			"type":      entryType,
			"payload":   payload,
		})
		if mErr != nil {
			return mErr
		}
		rolloutBuf.Write(b)
		rolloutBuf.WriteByte('\n')
		return nil
	}

	sessionMeta := map[string]any{
		"id":          threadID,
		"timestamp":   ts,
		"cwd":         workDir,
		"originator":  "codex_cli_rs",
		"cli_version": "0.178.0",
		"source":      "cli",
	}
	if len(dynamicTools) > 0 {
		sessionMeta["dynamic_tools"] = dynamicTools
	}
	if wErr := writeRolloutLine("session_meta", sessionMeta); wErr != nil {
		return nil, wErr
	}

	callSeq := 0
	lastCallID := ""
	for _, m := range messages[idx:] {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "tool", "function":
			callID := strings.TrimSpace(m.ToolCallID)
			if callID == "" {
				if lastCallID != "" {
					callID = lastCallID
				} else {
					callSeq++
					callID = fmt.Sprintf("call_hist_%d", callSeq)
				}
			}
			if wErr := writeRolloutLine("response_item", map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  m.Content,
			}); wErr != nil {
				return nil, wErr
			}

		case "assistant", "model":
			if items := buildCodexRolloutContentItems(m, true); len(items) > 0 {
				if wErr := writeRolloutLine("response_item", map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": items,
				}); wErr != nil {
					return nil, wErr
				}
			}
			for _, tc := range m.ToolCalls {
				callID := strings.TrimSpace(tc.ID)
				if callID == "" {
					callSeq++
					callID = fmt.Sprintf("call_hist_%d", callSeq)
				}
				lastCallID = callID
				argsStr := tc.Function.Arguments
				if strings.TrimSpace(argsStr) == "" {
					argsStr = "{}"
				}
				if wErr := writeRolloutLine("response_item", map[string]any{
					"type":      "function_call",
					"name":      tc.Function.Name,
					"arguments": argsStr,
					"call_id":   callID,
				}); wErr != nil {
					return nil, wErr
				}
			}

		case "system", "developer":
			if items := buildCodexRolloutContentItems(m, false); len(items) > 0 {
				if wErr := writeRolloutLine("response_item", map[string]any{
					"type":    "message",
					"role":    "developer",
					"content": items,
				}); wErr != nil {
					return nil, wErr
				}
			}

		default:
			if items := buildCodexRolloutContentItems(m, false); len(items) > 0 {
				if wErr := writeRolloutLine("response_item", map[string]any{
					"type":    "message",
					"role":    "user",
					"content": items,
				}); wErr != nil {
					return nil, wErr
				}
			}
		}
	}

	// Ensure at least one message item exists in the rollout if the request only had system messages.
	if idx >= len(messages) {
		_ = writeRolloutLine("response_item", map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": "\u200b"},
			},
		})
	}

	if wErr := os.WriteFile(rolloutPath, rolloutBuf.Bytes(), 0o600); wErr != nil {
		return nil, fmt.Errorf("codex passthrough rollout: %w", wErr)
	}

	// Build clean config.toml inside isolated CODEX_HOME.
	var cfg strings.Builder
	if model != "" {
		fmt.Fprintf(&cfg, "model = %s\n", strconv.Quote(model))
	}
	if customBaseURL != "" {
		cfg.WriteString("model_provider = \"voidwaifu_custom\"\n")
	} else if forceOpenAIProvider {
		cfg.WriteString("model_provider = \"openai\"\n")
	} else if origCodexHome != "" {
		// If using direct `codex` profile without custom base URL, inherit provider config if present.
		if origCfg, rErr := os.ReadFile(filepath.Join(origCodexHome, "config.toml")); rErr == nil && len(origCfg) > 0 {
			// Copy only [model_providers.*] and model_provider / model defaults if model wasn't overridden.
			inheritDirectCodexProviderConfig(&cfg, string(origCfg), model == "")
		}
	}
	if effort != "" {
		fmt.Fprintf(&cfg, "model_reasoning_effort = %s\n", strconv.Quote(effort))
	}
	fmt.Fprintf(&cfg, "model_instructions_file = %s\n", strconv.Quote(instrPath))
	cfg.WriteString("developer_instructions = \"\"\n")
	cfg.WriteString("include_environment_context = false\n")
	cfg.WriteString("include_permissions_instructions = false\n")
	cfg.WriteString("include_apps_instructions = false\n")
	cfg.WriteString("include_collaboration_mode_instructions = false\n")
	cfg.WriteString("suppress_unstable_features_warning = true\n")
	if enableBuiltInTools {
		cfg.WriteString("web_search = \"live\"\n\n")
	} else {
		cfg.WriteString("web_search = \"disabled\"\n\n")
	}

	var shellSetPairs []string
	if realHome != "" {
		shellSetPairs = append(shellSetPairs, fmt.Sprintf("HOME = %s", strconv.Quote(realHome)))
	}
	if tmpBase != "" {
		shellSetPairs = append(shellSetPairs, fmt.Sprintf("TMPDIR = %s", strconv.Quote(tmpBase)))
	}
	if len(shellSetPairs) > 0 {
		cfg.WriteString("[shell_environment_policy]\n")
		cfg.WriteString("inherit = \"all\"\n")
		fmt.Fprintf(&cfg, "set = { %s }\n\n", strings.Join(shellSetPairs, ", "))
	}

	if enableBuiltInTools {
		cfg.WriteString("[agents]\nenabled = true\n\n")
	} else {
		cfg.WriteString("[agents]\nenabled = false\n\n")
	}
	cfg.WriteString("[features]\n")
	for _, feat := range []string{
		"memories = false",
		fmt.Sprintf("shell_tool = %t", enableBuiltInTools),
		fmt.Sprintf("unified_exec = %t", enableBuiltInTools),
		"sleep_tool = false",
		"skip_host_skill_discovery = true",
		"apps = false",
		"goals = false",
		"defer_goal_tools = false",
		"defer_async_user_messaging = false",
		fmt.Sprintf("image_generation = %t", enableBuiltInTools),
		fmt.Sprintf("view_image = %t", enableBuiltInTools),
		"plugins = false",
		"remote_plugin = false",
		"plugin_sharing = false",
		"tool_suggest = false",
	} {
		cfg.WriteString(feat + "\n")
	}
	fmt.Fprintf(&cfg, "\n[projects.%s]\ntrust_level = \"trusted\"\n", strconv.Quote(workDir))

	if customBaseURL != "" {
		cfg.WriteString("\n[model_providers.voidwaifu_custom]\n")
		cfg.WriteString("name = \"voidwaifu_custom\"\n")
		fmt.Fprintf(&cfg, "base_url = %s\n", strconv.Quote(customBaseURL))
		if secret != "" {
			cfg.WriteString("env_key = \"OPENAI_API_KEY\"\n")
		}
		cfg.WriteString("wire_api = \"responses\"\n")
		cfg.WriteString("supports_websockets = false\n")
	}

	if wErr := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg.String()), 0o600); wErr != nil {
		return nil, fmt.Errorf("codex passthrough config: %w", wErr)
	}

	childOverrides := map[string]string{
		"CODEX_HOME": codexHome,
		"HOME":       fakeHome,
	}
	if tmpBase != "" {
		childOverrides["TMPDIR"] = tmpBase
		for _, altKey := range []string{"TMP", "TEMP"} {
			if altVal := strings.TrimSpace(envLookupValue(baseEnv, altKey)); altVal != "" && !isWritableTempDir(altVal, false) {
				childOverrides[altKey] = tmpBase
			}
		}
	}
	childEnv := replaceEnvValues(baseEnv, childOverrides)

	cmd := exec.CommandContext(ctx, binPath, "app-server", "--listen", "stdio://")
	cmd.Dir = workDir
	cmd.Env = childEnv

	stderrBuf := &boundedBuffer{max: 16 * 1024}
	cmd.Stderr = stderrBuf

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex app-server stdin: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codex app-server stdout: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}
	defer func() {
		_ = stdinPipe.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	var writeMu sync.Mutex
	sendRPC := func(msg map[string]any) error {
		b, mErr := json.Marshal(msg)
		if mErr != nil {
			return mErr
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, wErr := stdinPipe.Write(append(b, '\n'))
		return wErr
	}

	var (
		contentBuf      strings.Builder
		reasoningBuf    strings.Builder
		toolCalls       []ToolCall
		usage           Usage
		rpcErr          error
		sawMsgDelta     bool
		sawRsnDelta     bool
		lastToolSummary = make(map[string]string)
	)

	initReady := make(chan error, 1)
	resumeReady := make(chan error, 1)
	turnDone := make(chan struct{})
	var doneOnce sync.Once
	finishTurn := func() {
		doneOnce.Do(func() { close(turnDone) })
	}

	go func() {
		defer finishTurn()
		br := bufio.NewReaderSize(stdoutPipe, 128*1024)
		for {
			line, readErr := br.ReadBytes('\n')
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var env struct {
					ID     *int            `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
					Result json.RawMessage `json:"result"`
					Error  *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if json.Unmarshal(trimmed, &env) == nil {
					if env.Method == "" && env.ID != nil {
						var stepErr error
						if env.Error != nil {
							stepErr = errors.New(redactSecret(env.Error.Message, secret))
						}
						switch *env.ID {
						case 1:
							select {
							case initReady <- stepErr:
							default:
							}
						case 2:
							select {
							case resumeReady <- stepErr:
							default:
							}
						case 3:
							if stepErr != nil {
								rpcErr = stepErr
								finishTurn()
								return
							}
						}
					} else {
						switch env.Method {
						case "item/agentMessage/delta":
							var p struct {
								Delta string `json:"delta"`
							}
							if json.Unmarshal(env.Params, &p) == nil && p.Delta != "" {
								sawMsgDelta = true
								contentBuf.WriteString(p.Delta)
								if onDelta != nil {
									onDelta(StreamDelta{Content: p.Delta})
								}
							}

						case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
							var p struct {
								Delta string `json:"delta"`
							}
							if json.Unmarshal(env.Params, &p) == nil && p.Delta != "" {
								sawRsnDelta = true
								reasoningBuf.WriteString(p.Delta)
								if onDelta != nil {
									onDelta(StreamDelta{Reasoning: p.Delta})
								}
							}

						case "thread/tokenUsage/updated":
							var p struct {
								TokenUsage struct {
									Last struct {
										InputTokens  int `json:"inputTokens"`
										OutputTokens int `json:"outputTokens"`
										TotalTokens  int `json:"totalTokens"`
									} `json:"last"`
								} `json:"tokenUsage"`
							}
							if json.Unmarshal(env.Params, &p) == nil {
								if p.TokenUsage.Last.InputTokens > 0 || p.TokenUsage.Last.OutputTokens > 0 {
									usage = Usage{
										PromptTokens:     p.TokenUsage.Last.InputTokens,
										CompletionTokens: p.TokenUsage.Last.OutputTokens,
										TotalTokens:      p.TokenUsage.Last.TotalTokens,
									}
								}
							}

						case "item/tool/call":
							var p struct {
								CallID    string          `json:"callId"`
								Tool      string          `json:"tool"`
								Arguments json.RawMessage `json:"arguments"`
							}
							if json.Unmarshal(env.Params, &p) == nil && p.Tool != "" {
								argsStr := normalizeDynamicToolArgsJSON(p.Arguments)
								callID := strings.TrimSpace(p.CallID)
								if callID == "" {
									callID = "call_codex_1"
								}
								if req.ResponseToolName != "" && p.Tool == req.ResponseToolName {
									extracted := extractCarrierFieldText(p.Arguments, req.ResponseToolField)
									if extracted != "" {
										delta := computeIncrementalDelta(contentBuf.String(), extracted)
										if delta != "" {
											contentBuf.WriteString(delta)
											if onDelta != nil {
												onDelta(StreamDelta{Content: delta})
											}
										}
									}
								}
								toolCalls = append(toolCalls, ToolCall{
									ID:   callID,
									Type: "function",
									Function: ToolFunctionCall{
										Name:      p.Tool,
										Arguments: argsStr,
									},
								})
								finishTurn()
								return
							}

						case "item/started", "item/completed":
							var p struct {
								Item codexAppServerItem `json:"item"`
							}
							if json.Unmarshal(env.Params, &p) == nil {
								if summary := formatAppServerToolEvent(env.Method, &p.Item); summary != "" {
									itemKey := p.Item.ID
									if itemKey == "" {
										itemKey = p.Item.Type
									}
									if lastToolSummary[itemKey] != summary {
										lastToolSummary[itemKey] = summary
										if onDelta != nil {
											onDelta(StreamDelta{ToolEvent: summary})
										}
									}
								}
								if env.Method == "item/completed" {
									switch p.Item.Type {
									case "agentMessage":
										if !sawMsgDelta && p.Item.Text != "" {
											delta := computeIncrementalDelta(contentBuf.String(), p.Item.Text)
											if delta != "" {
												contentBuf.WriteString(delta)
												if onDelta != nil {
													onDelta(StreamDelta{Content: delta})
												}
											}
										}
									case "reasoning":
										if !sawRsnDelta && len(p.Item.Summary) > 0 {
											joined := strings.Join(p.Item.Summary, "\n")
											delta := computeIncrementalDelta(reasoningBuf.String(), joined)
											if delta != "" {
												reasoningBuf.WriteString(delta)
												if onDelta != nil {
													onDelta(StreamDelta{Reasoning: delta})
												}
											}
										}
									}
								}
							}

						case "error":
							var p struct {
								Message string `json:"message"`
								Error   *struct {
									Message string `json:"message"`
								} `json:"error"`
								WillRetry bool `json:"willRetry"`
							}
							if json.Unmarshal(env.Params, &p) == nil && !p.WillRetry {
								msg := strings.TrimSpace(p.Message)
								if p.Error != nil && strings.TrimSpace(p.Error.Message) != "" {
									msg = strings.TrimSpace(p.Error.Message)
								}
								if msg != "" {
									rpcErr = errors.New(redactSecret(msg, secret))
								}
							}

						case "turn/completed":
							var p struct {
								Turn struct {
									Status string `json:"status"`
									Error  *struct {
										Message string `json:"message"`
									} `json:"error"`
								} `json:"turn"`
							}
							if json.Unmarshal(env.Params, &p) == nil {
								if p.Turn.Error != nil && strings.TrimSpace(p.Turn.Error.Message) != "" {
									rpcErr = errors.New(redactSecret(strings.TrimSpace(p.Turn.Error.Message), secret))
								} else if p.Turn.Status == "failed" && rpcErr == nil {
									rpcErr = errors.New("codex turn failed")
								}
							}
							finishTurn()
							return
						}
					}
				}
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) && rpcErr == nil {
					rpcErr = readErr
				}
				return
			}
		}
	}()

	// 1. initialize (enable experimentalApi so dynamic_tools & item/tool/call are active)
	if err := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"clientInfo":   map[string]any{"name": "voidwaifu", "version": "1.0.0"},
			"capabilities": map[string]any{"experimentalApi": true},
		},
	}); err != nil {
		return nil, fmt.Errorf("codex initialize write: %w", err)
	}

	select {
	case err := <-initReady:
		if err != nil {
			return nil, fmt.Errorf("codex initialize: %w", err)
		}
	case <-turnDone:
		if rpcErr != nil {
			return nil, fmt.Errorf("codex: %w", rpcErr)
		}
		return nil, formatCLIExitError("codex", errors.New("app-server exited during initialize"), stderrBuf.String(), secret)
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	_ = sendRPC(map[string]any{"jsonrpc": "2.0", "method": "initialized"})

	// 2. thread/resume from synthetic multi-role rollout
	resumeParams := map[string]any{
		"threadId":               threadID,
		"path":                   rolloutPath,
		"cwd":                    workDir,
		"approvalPolicy":         "never",
		"sandbox":                sandbox,
		"developerInstructions":  "",
		"persistExtendedHistory": false,
	}
	if model != "" {
		resumeParams["model"] = model
	}
	if err := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "thread/resume",
		"params":  resumeParams,
	}); err != nil {
		return nil, fmt.Errorf("codex thread/resume write: %w", err)
	}

	select {
	case err := <-resumeReady:
		if err != nil {
			return nil, fmt.Errorf("codex thread/resume: %w", err)
		}
	case <-turnDone:
		if rpcErr != nil {
			return nil, fmt.Errorf("codex: %w", rpcErr)
		}
		return nil, formatCLIExitError("codex", errors.New("app-server exited during thread/resume"), stderrBuf.String(), secret)
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// 3. turn/start with empty input (all turns & tool outputs are already in the rollout)
	turnParams := map[string]any{
		"threadId": threadID,
		"input":    []any{},
	}
	if effort != "" {
		turnParams["effort"] = effort
	}
	if err := sendRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "turn/start",
		"params":  turnParams,
	}); err != nil {
		return nil, fmt.Errorf("codex turn/start write: %w", err)
	}

	select {
	case <-turnDone:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if rpcErr != nil {
		return nil, fmt.Errorf("codex: %w", rpcErr)
	}

	finishReason := "stop"
	if len(toolCalls) > 0 {
		finishReason = "tool_calls"
	}
	if usage.TotalTokens == 0 && (usage.PromptTokens > 0 || usage.CompletionTokens > 0) {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if onDelta != nil {
		uCopy := usage
		onDelta(StreamDelta{
			FinishReason: finishReason,
			Usage:        &uCopy,
		})
	}

	return &GenerateResult{
		Content:      contentBuf.String(),
		Reasoning:    reasoningBuf.String(),
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
		Model:        model,
		RoutedVia:    "codex",
		Usage:        usage,
	}, nil
}

func normalizeDynamicToolArgsJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}"
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			if strings.TrimSpace(s) == "" {
				return "{}"
			}
			return s
		}
	}
	return string(trimmed)
}

func extractCarrierFieldText(raw json.RawMessage, field string) string {
	if field == "" {
		field = "response"
	}
	argsStr := normalizeDynamicToolArgsJSON(raw)
	var obj map[string]any
	if json.Unmarshal([]byte(argsStr), &obj) == nil && obj != nil {
		if s, ok := obj[field].(string); ok {
			return s
		}
		for _, k := range []string{"response", "content", "story_text"} {
			if s, ok := obj[k].(string); ok {
				return s
			}
		}
	}
	return ""
}

func inheritDirectCodexProviderConfig(dst *strings.Builder, src string, includeModel bool) {
	lines := strings.Split(src, "\n")
	inProviderBlock := false
	var providerBlocks strings.Builder
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inProviderBlock = strings.HasPrefix(trimmed, "[model_providers.")
			if inProviderBlock {
				providerBlocks.WriteString("\n" + trimmed + "\n")
			}
			continue
		}
		if inProviderBlock {
			providerBlocks.WriteString(rawLine + "\n")
			continue
		}
		k, _, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "model_provider" || (includeModel && key == "model") {
			dst.WriteString(rawLine + "\n")
		}
	}
	if providerBlocks.Len() > 0 {
		dst.WriteString(providerBlocks.String())
	}
}

type codexAppServerItem struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Text     string   `json:"text"`
	Summary  []string `json:"summary"`
	Command  string   `json:"command"`
	Query    string   `json:"query"`
	Tool     string   `json:"tool"`
	Server   string   `json:"server"`
	Status   string   `json:"status"`
	ExitCode *int     `json:"exitCode"`
	Changes  []any    `json:"changes"`
}

func formatAppServerToolEvent(method string, item *codexAppServerItem) string {
	if item == nil {
		return ""
	}
	phase := strings.TrimPrefix(method, "item/")
	if item.Status != "" {
		phase = item.Status
	}
	switch item.Type {
	case "commandExecution":
		detail := strings.TrimSpace(item.Command)
		if len(detail) > 160 {
			detail = detail[:160] + "..."
		}
		if item.ExitCode != nil {
			return fmt.Sprintf("command_execution [%s, exit=%d]: %s", phase, *item.ExitCode, detail)
		}
		return fmt.Sprintf("command_execution [%s]: %s", phase, detail)
	case "webSearch":
		detail := strings.TrimSpace(item.Query)
		if detail == "" {
			detail = strings.TrimSpace(item.Text)
		}
		return fmt.Sprintf("web_search [%s]: %s", phase, detail)
	case "mcpToolCall":
		toolName := strings.TrimSpace(item.Tool)
		if item.Server != "" && toolName != "" {
			toolName = item.Server + "/" + toolName
		}
		return fmt.Sprintf("mcp_tool_call [%s]: %s", phase, toolName)
	case "fileChange":
		return fmt.Sprintf("file_change [%s]: %d file(s)", phase, len(item.Changes))
	case "imageGeneration":
		return fmt.Sprintf("image_generation [%s]", phase)
	default:
		return ""
	}
}

func adaptCarrierTextForBuiltInTools(text, toolName, fieldName string) string {
	if text == "" || toolName == "" {
		return text
	}
	if fieldName == "" {
		fieldName = "response"
	}
	singlePrompt := fmt.Sprintf(
		`Deliver the entire reply exclusively via a single call to the %s function, passing {"%s":"<complete text>"}. Preserve every format tag or structure requested by the conversation without adding unrequested headers or status boxes. Leave ordinary assistant text outside the tool call empty.`,
		toolName, fieldName,
	)
	withExternalPrompt := fmt.Sprintf(
		`When built-in or external tools (for example exec_command, write_stdin, web_search, view_image, or agents) are needed, invoke those tools first as usual. Once you have the necessary facts or results and are ready to write the final reply, emit the entire final answer through one %s tool call with {"%s":"<complete text>"}, following the conversation's required tags and structure without extra wrapper notes. Do not output plain assistant prose outside tool calls.`,
		toolName, fieldName,
	)
	singleSystemRule := fmt.Sprintf(
		`[Delivery channel] The final reply for this turn must be delivered only through a single call to the %s function with {"%s":"<complete text>"}. Put the whole reply, in the exact format this conversation requires, inside that argument. Do not write any assistant text outside the function call.`,
		toolName, fieldName,
	)
	withExternalSystemRule := fmt.Sprintf(
		`[Delivery channel] When built-in or external tools are needed, invoke them first as usual; once ready, deliver the final reply for this turn through one call to the %s function with {"%s":"<complete text>"}. Put the whole reply, in the exact format this conversation requires, inside that argument. Do not write plain assistant text outside tool calls.`,
		toolName, fieldName,
	)
	out := strings.ReplaceAll(text, singlePrompt, withExternalPrompt)
	out = strings.ReplaceAll(out, singleSystemRule, withExternalSystemRule)
	return out
}

func adaptMessagesForBuiltInAndCarrierTools(msgs []Message, toolName, fieldName string) []Message {
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		mCopy := m
		mCopy.Content = adaptCarrierTextForBuiltInTools(m.Content, toolName, fieldName)
		if len(m.ContentParts) > 0 {
			parts := make([]ContentPart, len(m.ContentParts))
			for j, p := range m.ContentParts {
				pCopy := p
				if pCopy.Text != "" {
					pCopy.Text = adaptCarrierTextForBuiltInTools(pCopy.Text, toolName, fieldName)
				}
				parts[j] = pCopy
			}
			mCopy.ContentParts = parts
		}
		out[i] = mCopy
	}
	return out
}
