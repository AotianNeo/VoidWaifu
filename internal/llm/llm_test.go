package llm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeCLIScript(t *testing.T, name string, scriptBody string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test skipped on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+scriptBody+"\n"), 0o755); err != nil {
		t.Fatalf("write fake CLI %s: %v", name, err)
	}
	return path
}

func TestStrictCLIRoutingMapping(t *testing.T) {
	cases := []struct {
		provider string
		want     string
	}{
		{"openai", "codex"},
		{"codex", "codex"},
		{"codex-cli", "codex"},
		{"openai-compatible", "codex"},
		{"openrouter", "codex"},
		{"deepseek", "codex"},
		{"custom", "codex"},
		{"anthropic", "claude"},
		{"claude", "claude"},
		{"claude-cli", "claude"},
		{"claude-code", "claude"},
		{"anthropic-compatible", "claude"},
		{"grok", "grok"},
		{"xai", "grok"},
		{"agy", "agy"},
		{"google", "agy"},
		{"gemini", "agy"},
	}

	for _, tc := range cases {
		got := ResolveCLIEngine(tc.provider)
		if got != tc.want {
			t.Errorf("ResolveCLIEngine(%q) = %q, want %q", tc.provider, got, tc.want)
		}
	}
}

func TestOpenAIRoutesExclusivelyViaCodexWithEnvOnlySecrets(t *testing.T) {
	argLog := filepath.Join(t.TempDir(), "codex-args.txt")
	envLog := filepath.Join(t.TempDir(), "codex-env.txt")
	stdinLog := filepath.Join(t.TempDir(), "codex-stdin.txt")

	fakeCodex := writeFakeCLIScript(t, "codex", `
printf '%s\n' "$@" > "`+argLog+`"
printf 'OPENAI_BASE_URL=%s\nOPENAI_API_KEY=%s\n' "$OPENAI_BASE_URL" "$OPENAI_API_KEY" > "`+envLog+`"
cat > "`+stdinLog+`"
printf '%s\n' '{"type":"thread.started","thread_id":"thr_test_1"}'
printf '%s\n' '{"type":"item.updated","item":{"type":"reasoning","text":"Planning reply..."}}'
printf '%s\n' '{"type":"item.updated","item":{"type":"agent_message","text":"Hello "}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"Hello from Codex!"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":42,"output_tokens":11}}'
`)

	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) {
		if engine != "codex" {
			t.Fatalf("expected engine codex for openai provider, got %q", engine)
		}
		return fakeCodex, nil
	}

	var streamedContent strings.Builder
	var streamedReasoning strings.Builder
	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider:        "openai",
		BaseURL:         "https://relay.example.invalid/v1",
		APIKey:          "sk-super-secret-env-only-9999",
		Model:           "gpt-5.4",
		Sandbox:         "read-only",
		ReasoningEffort: "medium",
		Stream:          true,
		Messages: []Message{
			{Role: "system", Content: "You are Seraphina."},
			{Role: "user", Content: "Greet me."},
		},
	}, func(d StreamDelta) {
		streamedContent.WriteString(d.Content)
		streamedReasoning.WriteString(d.Reasoning)
	})
	if err != nil {
		t.Fatalf("Generate via codex failed: %v", err)
	}

	if res.RoutedVia != "codex" {
		t.Fatalf("RoutedVia = %q, want codex", res.RoutedVia)
	}
	if res.Content != "Hello from Codex!" {
		t.Fatalf("Content = %q, want %q", res.Content, "Hello from Codex!")
	}
	if streamedContent.String() != "Hello from Codex!" {
		t.Fatalf("deduped streamed content = %q, want %q", streamedContent.String(), "Hello from Codex!")
	}
	if !strings.Contains(streamedReasoning.String(), "Planning reply...") {
		t.Fatalf("expected reasoning delta, got %q", streamedReasoning.String())
	}
	if res.Usage.PromptTokens != 42 || res.Usage.CompletionTokens != 11 || res.Usage.TotalTokens != 53 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}

	// Verify API key was NEVER passed on argv, custom model_provider override WAS passed,
	// and secrets were injected strictly via child env.
	argsBytes, _ := os.ReadFile(argLog)
	argsStr := string(argsBytes)
	if strings.Contains(argsStr, "sk-super-secret-env-only-9999") {
		t.Fatalf("SECURITY VIOLATION: API key leaked into codex argv: %s", argsStr)
	}
	for _, wantArg := range []string{
		`model_provider="voidwaifu_custom"`,
		`model_providers.voidwaifu_custom.base_url="https://relay.example.invalid/v1"`,
		`model_providers.voidwaifu_custom.env_key="OPENAI_API_KEY"`,
		`model_providers.voidwaifu_custom.wire_api="responses"`,
	} {
		if !strings.Contains(argsStr, wantArg) {
			t.Fatalf("expected codex custom provider override %q in argv, got:\n%s", wantArg, argsStr)
		}
	}
	envBytes, _ := os.ReadFile(envLog)
	if !strings.Contains(string(envBytes), "OPENAI_BASE_URL=https://relay.example.invalid/v1") {
		t.Fatalf("expected OPENAI_BASE_URL in child env, got: %s", string(envBytes))
	}
	if !strings.Contains(string(envBytes), "OPENAI_API_KEY=sk-super-secret-env-only-9999") {
		t.Fatalf("expected OPENAI_API_KEY in child env, got: %s", string(envBytes))
	}
	stdinBytes, _ := os.ReadFile(stdinLog)
	if !strings.Contains(string(stdinBytes), "You are Seraphina.") || !strings.Contains(string(stdinBytes), "Greet me.") {
		t.Fatalf("expected prompt on stdin, got: %s", string(stdinBytes))
	}
}

func TestAnthropicRoutesExclusivelyViaClaudeWithEnvOnlySecrets(t *testing.T) {
	argLog := filepath.Join(t.TempDir(), "claude-args.txt")
	envLog := filepath.Join(t.TempDir(), "claude-env.txt")

	fakeClaude := writeFakeCLIScript(t, "claude", `
printf '%s\n' "$@" > "`+argLog+`"
printf 'ANTHROPIC_BASE_URL=%s\nANTHROPIC_API_KEY=%s\nANTHROPIC_AUTH_TOKEN=%s\n' "$ANTHROPIC_BASE_URL" "$ANTHROPIC_API_KEY" "$ANTHROPIC_AUTH_TOKEN" > "`+envLog+`"
cat >/dev/null
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"Thinking via Claude..."}}}'
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Anthropic reply via Claude CLI"}}}'
printf '%s\n' '{"type":"result","result":"Anthropic reply via Claude CLI","usage":{"input_tokens":20,"output_tokens":7}}'
`)

	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) {
		if engine != "claude" {
			t.Fatalf("expected engine claude for anthropic provider, got %q", engine)
		}
		return fakeClaude, nil
	}

	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "anthropic",
		BaseURL:  "https://anthropic-relay.example.invalid",
		APIKey:   "sk-ant-secret-8888",
		Model:    "claude-sonnet-4-6",
		Stream:   true,
		Messages: []Message{{Role: "user", Content: "Hi Claude"}},
	}, nil)
	if err != nil {
		t.Fatalf("Generate via claude failed: %v", err)
	}
	if res.RoutedVia != "claude" {
		t.Fatalf("RoutedVia = %q, want claude", res.RoutedVia)
	}
	if res.Content != "Anthropic reply via Claude CLI" {
		t.Fatalf("Content = %q", res.Content)
	}
	if !strings.Contains(res.Reasoning, "Thinking via Claude...") {
		t.Fatalf("expected reasoning from claude stream, got %q", res.Reasoning)
	}

	argsBytes, _ := os.ReadFile(argLog)
	if strings.Contains(string(argsBytes), "sk-ant-secret-8888") {
		t.Fatalf("SECURITY VIOLATION: Anthropic key leaked into claude argv")
	}
	envBytes, _ := os.ReadFile(envLog)
	if !strings.Contains(string(envBytes), "ANTHROPIC_BASE_URL=https://anthropic-relay.example.invalid") ||
		!strings.Contains(string(envBytes), "ANTHROPIC_API_KEY=sk-ant-secret-8888") {
		t.Fatalf("expected Anthropic env injection, got: %s", string(envBytes))
	}
}

func TestMissingCLIBinaryErrorsWithoutDirectHTTPFallback(t *testing.T) {
	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) {
		return "", os.ErrNotExist
	}
	_, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "openai",
		APIKey:   "sk-ignored",
		Messages: []Message{{Role: "user", Content: "Test"}},
	}, nil)
	if err == nil {
		t.Fatalf("expected hard error when codex CLI is missing (no HTTP fallback)")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "codex") {
		t.Fatalf("expected clear codex error message, got: %v", err)
	}

	// Ensure ListModels returns clean JSON-serializable model list when resolver succeeds.
	client.BinaryResolver = func(engine string) (string, error) { return "/bin/true", nil }
	models, err := client.ListModels(context.Background(), "openai", "", "")
	if err != nil || len(models) == 0 {
		t.Fatalf("ListModels failed: %v (len=%d)", err, len(models))
	}
	b, _ := json.Marshal(models)
	if !strings.Contains(string(b), "gpt-5.4") {
		t.Fatalf("expected gpt-5.4 in codex curated models: %s", string(b))
	}
}

func TestAgyStreamJSONProtocolAndToolEvents(t *testing.T) {
	dir := t.TempDir()
	argLog := filepath.Join(dir, "agy_args.txt")
	stdinLog := filepath.Join(dir, "agy_stdin.txt")
	fakeAgy := filepath.Join(dir, "fake-agy")

	script := `#!/bin/sh
printf '%s\n' "$@" > "` + argLog + `"
cat > "` + stdinLog + `"
printf '%s\n' '{"event":"init","conversation_id":"conv-1","init":{"permission_mode":"always-proceed"}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"uname -s"}}}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"/tmp/demo.go"}}}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"write_to_file","tool_info":{"parameters":{"TargetFile":"/tmp/out.go"}}}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_index":4,"state":"ACTIVE","step_type":"agent_response","text_delta":"Hello from "}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_index":4,"state":"DONE","step_type":"agent_response","text_delta":"Agy CLI!","usage":{"input_tokens":120,"output_tokens":18,"total_tokens":138}}}'
printf '%s\n' '{"event":"result","result":{"status":"SUCCESS","response":"Hello from Agy CLI!","usage":{"input_tokens":120,"output_tokens":18,"total_tokens":138}}}'
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}

	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) {
		if engine != "agy" {
			t.Fatalf("expected engine agy, got %q", engine)
		}
		return fakeAgy, nil
	}

	var toolEvents []string
	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "agy",
		Sandbox:  "danger-full-access",
		WorkDir:  dir,
		Stream:   true,
		Messages: []Message{{Role: "user", Content: "Ping Agy"}},
	}, func(d StreamDelta) {
		if d.ToolEvent != "" {
			toolEvents = append(toolEvents, d.ToolEvent)
		}
	})
	if err != nil {
		t.Fatalf("Generate via agy failed: %v", err)
	}
	if res.RoutedVia != "agy" {
		t.Fatalf("RoutedVia = %q, want agy", res.RoutedVia)
	}
	if res.Content != "Hello from Agy CLI!" {
		t.Fatalf("Content = %q", res.Content)
	}
	if res.Usage.TotalTokens != 138 {
		t.Fatalf("Usage = %+v, want total 138", res.Usage)
	}
	if len(toolEvents) != 3 ||
		toolEvents[0] != "command: uname -s" ||
		toolEvents[1] != "read: /tmp/demo.go" ||
		toolEvents[2] != "file_change: /tmp/out.go" {
		t.Fatalf("unexpected agy toolEvents: %#v", toolEvents)
	}

	argsBytes, _ := os.ReadFile(argLog)
	argsStr := string(argsBytes)
	for _, flag := range []string{"--output-format", "stream-json", "--input-format", "--dangerously-skip-permissions"} {
		if !strings.Contains(argsStr, flag) {
			t.Fatalf("missing flag %q in agy args:\n%s", flag, argsStr)
		}
	}

	stdinBytes, _ := os.ReadFile(stdinLog)
	var envMsg struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(stdinBytes))), &envMsg); err != nil {
		t.Fatalf("agy stdin is not valid stream-json envelope: %v (raw: %s)", err, string(stdinBytes))
	}
	if envMsg.Event != "user" || !strings.Contains(envMsg.Message.Content, "Ping Agy") {
		t.Fatalf("unexpected agy stdin envelope: %+v", envMsg)
	}
}

func TestGrokHeadlessStreamJSONAndErrorParsing(t *testing.T) {
	argLog := filepath.Join(t.TempDir(), "grok-args.txt")
	fakeGrokOK := writeFakeCLIScript(t, "grok", `
printf '%s\n' "$@" > "`+argLog+`"
cat >/dev/null
printf '%s\n' '{"type":"delta","delta":{"reasoning":"Inspecting...","content":"Hello "}}'
printf '%s\n' '{"type":"delta","delta":{"content":"from Grok!"}}'
printf '%s\n' '{"type":"result","model":"grok-4","usage":{"prompt_tokens":15,"completion_tokens":5,"total_tokens":20}}'
`)

	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) {
		if engine != "grok" {
			t.Fatalf("expected engine grok, got %q", engine)
		}
		return fakeGrokOK, nil
	}

	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider:        "grok-cli",
		Sandbox:         "danger-full-access",
		ReasoningEffort: "medium",
		Stream:          true,
		Messages:        []Message{{Role: "user", Content: "Hi Grok"}},
	}, nil)
	if err != nil {
		t.Fatalf("Generate via grok failed: %v", err)
	}
	if res.RoutedVia != "grok" || res.Content != "Hello from Grok!" || res.Reasoning != "Inspecting..." {
		t.Fatalf("unexpected grok result: %+v", res)
	}
	argsBytes, _ := os.ReadFile(argLog)
	argsStr := string(argsBytes)
	for _, flag := range []string{"-p", "--output-format", "streaming-json", "--no-memory", "--always-approve", "--reasoning-effort", "medium"} {
		if !strings.Contains(argsStr, flag) {
			t.Fatalf("missing flag %q in grok args:\n%s", flag, argsStr)
		}
	}

	// Verify string error messages like {"type":"error","message":"Not signed in..."} surface cleanly.
	fakeGrokErr := writeFakeCLIScript(t, "grok", `
cat >/dev/null
printf '%s\n' '{"type":"error","message":"Not signed in. Run grok login."}'
exit 1
`)
	client.BinaryResolver = func(engine string) (string, error) { return fakeGrokErr, nil }
	_, err = client.Generate(context.Background(), GenerateRequest{
		Provider: "grok-cli",
		Messages: []Message{{Role: "user", Content: "Hi Grok"}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Not signed in") {
		t.Fatalf("expected clean grok auth error, got: %v", err)
	}
}

func TestCodexProviderOverrideModesAndValidation(t *testing.T) {
	argLog := filepath.Join(t.TempDir(), "codex-args.txt")
	fakeCodex := writeFakeCLIScript(t, "codex", `
printf '%s\n' "$@" > "`+argLog+`"
cat >/dev/null
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"OK"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":1}}'
`)

	client := NewClient("")
	client.BinaryResolver = func(engine string) (string, error) { return fakeCodex, nil }

	// 1. Direct codex login without custom base_url must NOT inject model_provider overrides.
	if _, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "codex",
		Messages: []Message{{Role: "user", Content: "Hi"}},
	}, nil); err != nil {
		t.Fatalf("direct codex Generate failed: %v", err)
	}
	argsBytes, _ := os.ReadFile(argLog)
	if strings.Contains(string(argsBytes), "model_provider=") {
		t.Fatalf("direct codex should preserve ~/.codex/config.toml, got argv:\n%s", string(argsBytes))
	}

	// 2. Local custom endpoint without API key must set voidwaifu_custom base_url without env_key.
	if _, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "custom",
		BaseURL:  "http://127.0.0.1:2048/v1/",
		Model:    "gemini-4-neon",
		Messages: []Message{{Role: "user", Content: "Hi"}},
	}, nil); err != nil {
		t.Fatalf("keyless custom Generate failed: %v", err)
	}
	argsBytes, _ = os.ReadFile(argLog)
	argsStr := string(argsBytes)
	if !strings.Contains(argsStr, `model_providers.voidwaifu_custom.base_url="http://127.0.0.1:2048/v1"`) {
		t.Fatalf("expected normalized custom base_url in argv, got:\n%s", argsStr)
	}
	if strings.Contains(argsStr, "env_key=") {
		t.Fatalf("keyless custom endpoint must not set env_key, got:\n%s", argsStr)
	}

	// 3. Invalid scheme base_url must be rejected before spawning CLI.
	if _, err := client.Generate(context.Background(), GenerateRequest{
		Provider: "custom",
		BaseURL:  "file:///etc/passwd",
		Messages: []Message{{Role: "user", Content: "Hi"}},
	}, nil); err == nil {
		t.Fatalf("expected error for non-http base_url")
	}
}

func TestCLIToolTranscript(t *testing.T) {
	req := GenerateRequest{Messages: []Message{
		{Role: "developer", Content: "rules"},
		{Role: "assistant", Content: "preface", ToolCalls: []ToolCall{{ID: "a", Function: ToolFunctionCall{Name: "read_turn_input", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "a", Content: "actual turn"},
		{Role: "function", Content: "anonymous result"},
	}, Tools: []ToolDefinition{{Function: ToolFunctionDef{Name: "lookup", Description: "search notes"}}}}
	got := formatMessagesForCLI(req)
	for _, part := range []string{"[System]\nrules", "=== Declared Tools ===\nlookup: search notes", "preface\n[Tool Call: read_turn_input({})]", "[Tool Result: read_turn_input (a)]\nactual turn", "[Tool Result]\nanonymous result"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %s", part, got)
		}
	}
	req.ResponseToolName, req.ResponseToolField = "submit_story_output", "response"
	got = formatMessagesForCLI(req)
	if strings.Contains(got, "Declared Tools") || !strings.Contains(got, "submit_story_output tool's response argument") {
		t.Fatal(got)
	}
}
