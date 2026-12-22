package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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

func TestRealCodexAppServerPassthroughPreservesMultiRoleWire(t *testing.T) {
	realCodex, err := exec.LookPath("codex")
	if err != nil || !supportsCodexAppServer(realCodex) {
		t.Skip("real codex app-server binary not installed")
	}

	var (
		mu       sync.Mutex
		wireJSON string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		if wireJSON == "" {
			wireJSON = string(raw)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_tw", "object": "response", "status": "in_progress", "output": []any{}}},
			{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "rs_1", "type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": ""}}}},
			{"type": "response.reasoning_summary_text.delta", "item_id": "rs_1", "output_index": 0, "summary_index": 0, "delta": "Silent thought"},
			{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"id": "rs_1", "type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": "Silent thought"}}}},
			{"type": "response.output_item.added", "output_index": 1, "item": map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_story_99", "name": "submit_story_output", "arguments": "", "status": "in_progress"}},
			{"type": "response.function_call_arguments.done", "item_id": "fc_1", "output_index": 1, "arguments": `{"response":"Pure multi-role Twintail story output!"}`},
			{"type": "response.output_item.done", "output_index": 1, "item": map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_story_99", "name": "submit_story_output", "arguments": `{"response":"Pure multi-role Twintail story output!"}`, "status": "completed"}},
			{"type": "response.completed", "response": map[string]any{"id": "resp_tw", "object": "response", "status": "completed", "usage": map[string]any{"input_tokens": 88, "output_tokens": 22, "total_tokens": 110}, "output": []any{
				map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_story_99", "name": "submit_story_output", "arguments": `{"response":"Pure multi-role Twintail story output!"}`, "status": "completed"},
			}}},
		}
		for _, ev := range events {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], b)
		}
	}))
	defer upstream.Close()

	client := NewClient("")
	var streamed strings.Builder
	var reasoning strings.Builder
	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider:          "custom",
		BaseURL:           upstream.URL + "/v1",
		APIKey:            "test-local-proxy-key",
		Model:             "gemini-4-neon",
		PassthroughMode:   true,
		ResponseToolName:  "submit_story_output",
		ResponseToolField: "response",
		Tools: []ToolDefinition{
			{
				Type: "function",
				Function: ToolFunctionDef{
					Name:        "read_turn_input",
					Description: "Read turn input",
					Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
				},
			},
			{
				Type: "function",
				Function: ToolFunctionDef{
					Name:        "submit_story_output",
					Description: "Emit full story reply",
					Parameters: map[string]any{
						"type":       "object",
						"properties": map[string]any{"response": map[string]any{"type": "string"}},
						"required":   []string{"response"},
					},
				},
			},
		},
		Messages: []Message{
			{Role: "user", Content: "[Session-ID: 7788]\nDemoted preset context"},
			{Role: "assistant", Content: "Acknowledged."},
			{
				Role:      "assistant",
				ToolCalls: []ToolCall{{ID: "call_read_input_0", Type: "function", Function: ToolFunctionCall{Name: "read_turn_input", Arguments: "{}"}}},
			},
			{
				Role:       "tool",
				ToolCallID: "call_read_input_0",
				Name:       "read_turn_input",
				Content:    `{"user_input":"Continue the story"}`,
			},
		},
	}, func(d StreamDelta) {
		streamed.WriteString(d.Content)
		reasoning.WriteString(d.Reasoning)
	})
	if err != nil {
		t.Fatalf("passthrough Generate failed: %v", err)
	}

	if res.Content != "Pure multi-role Twintail story output!" || streamed.String() != "Pure multi-role Twintail story output!" {
		t.Fatalf("unexpected content=%q streamed=%q", res.Content, streamed.String())
	}
	if !strings.Contains(reasoning.String(), "Silent thought") {
		t.Fatalf("expected reasoning delta, got %q", reasoning.String())
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "submit_story_output" {
		t.Fatalf("expected native submit_story_output tool call, got %+v", res.ToolCalls)
	}

	mu.Lock()
	captured := wireJSON
	mu.Unlock()
	if captured == "" {
		t.Fatal("upstream captured empty wire payload")
	}

	for _, forbidden := range []string{
		"You are a coding agent",
		"<skills_instructions>",
		"<environment_context>",
		"=== System Instructions & Context ===",
		"=== Conversation Transcript ===",
		"The host automatically packages your reply",
	} {
		if strings.Contains(captured, forbidden) {
			t.Fatalf("wire payload leaked forbidden pollution %q:\n%s", forbidden, captured)
		}
	}

	var parsed struct {
		Tools []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"tools"`
		Input []struct {
			Type   string `json:"type"`
			Role   string `json:"role"`
			Name   string `json:"name"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(captured), &parsed); err != nil {
		t.Fatalf("unmarshal wire payload: %v", err)
	}

	toolSet := make(map[string]bool)
	for _, tl := range parsed.Tools {
		if tl.Name != "" {
			toolSet[tl.Name] = true
		} else if tl.Type != "" {
			toolSet[tl.Type] = true
		}
	}
	for _, wantTool := range []string{"read_turn_input", "submit_story_output", "exec_command", "write_stdin", "view_image", "web_search"} {
		if !toolSet[wantTool] {
			t.Fatalf("expected tool %q in wire tools (built-in + carrier tools preserved), got %+v", wantTool, parsed.Tools)
		}
	}
	if len(parsed.Input) != 5 {
		t.Fatalf("expected 5 multi-role input items (developer + user + assistant + function_call + function_call_output), got %d: %+v", len(parsed.Input), parsed.Input)
	}
	if parsed.Input[1].Role != "user" || parsed.Input[2].Role != "assistant" ||
		parsed.Input[3].Type != "function_call" || parsed.Input[3].Name != "read_turn_input" ||
		parsed.Input[4].Type != "function_call_output" || parsed.Input[4].CallID != "call_read_input_0" {
		t.Fatalf("unexpected wire input topology: %+v", parsed.Input)
	}
}

func TestRealCodexAppServerPassthroughExecutesBuiltInToolThenCarrier(t *testing.T) {
	realCodex, err := exec.LookPath("codex")
	if err != nil || !supportsCodexAppServer(realCodex) {
		t.Skip("real codex app-server binary not installed")
	}

	workDir := t.TempDir()
	markerFile := filepath.Join(workDir, "probe.txt")
	if err := os.WriteFile(markerFile, []byte("BUILTIN_EXEC_VALUE_42"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		reqCount int
		step2Raw string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqCount++
		step := reqCount
		if step == 2 {
			step2Raw = string(raw)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var events []map[string]any
		if step == 1 {
			cmdArgs, _ := json.Marshal(map[string]any{"cmd": "cat probe.txt"})
			events = []map[string]any{
				{"type": "response.created", "response": map[string]any{"id": "resp_s1", "object": "response", "status": "in_progress", "output": []any{}}},
				{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "fc_exec", "type": "function_call", "call_id": "call_exec_1", "name": "exec_command", "arguments": "", "status": "in_progress"}},
				{"type": "response.function_call_arguments.done", "item_id": "fc_exec", "output_index": 0, "arguments": string(cmdArgs)},
				{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"id": "fc_exec", "type": "function_call", "call_id": "call_exec_1", "name": "exec_command", "arguments": string(cmdArgs), "status": "completed"}},
				{"type": "response.completed", "response": map[string]any{"id": "resp_s1", "object": "response", "status": "completed", "usage": map[string]any{"input_tokens": 30, "output_tokens": 12, "total_tokens": 42}, "output": []any{
					map[string]any{"id": "fc_exec", "type": "function_call", "call_id": "call_exec_1", "name": "exec_command", "arguments": string(cmdArgs), "status": "completed"},
				}}},
			}
		} else {
			events = []map[string]any{
				{"type": "response.created", "response": map[string]any{"id": "resp_s2", "object": "response", "status": "in_progress", "output": []any{}}},
				{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "fc_story", "type": "function_call", "call_id": "call_story_2", "name": "submit_story_output", "arguments": "", "status": "in_progress"}},
				{"type": "response.function_call_arguments.done", "item_id": "fc_story", "output_index": 0, "arguments": `{"response":"Read probe: BUILTIN_EXEC_VALUE_42"}`},
				{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"id": "fc_story", "type": "function_call", "call_id": "call_story_2", "name": "submit_story_output", "arguments": `{"response":"Read probe: BUILTIN_EXEC_VALUE_42"}`, "status": "completed"}},
				{"type": "response.completed", "response": map[string]any{"id": "resp_s2", "object": "response", "status": "completed", "usage": map[string]any{"input_tokens": 50, "output_tokens": 16, "total_tokens": 66}, "output": []any{
					map[string]any{"id": "fc_story", "type": "function_call", "call_id": "call_story_2", "name": "submit_story_output", "arguments": `{"response":"Read probe: BUILTIN_EXEC_VALUE_42"}`, "status": "completed"},
				}}},
			}
		}
		for _, ev := range events {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], b)
		}
	}))
	defer upstream.Close()

	client := NewClient("")
	var toolEvents []string
	res, err := client.Generate(context.Background(), GenerateRequest{
		Provider:          "custom",
		BaseURL:           upstream.URL + "/v1",
		APIKey:            "test-key",
		Model:             "gemini-4-neon",
		Sandbox:           "danger-full-access",
		WorkDir:           workDir,
		PassthroughMode:   true,
		ResponseToolName:  "submit_story_output",
		ResponseToolField: "response",
		Tools: []ToolDefinition{
			{
				Type: "function",
				Function: ToolFunctionDef{
					Name:        "submit_story_output",
					Description: "Emit full story reply",
					Parameters: map[string]any{
						"type":       "object",
						"properties": map[string]any{"response": map[string]any{"type": "string"}},
						"required":   []string{"response"},
					},
				},
			},
		},
		Messages: []Message{
			{Role: "user", Content: "Read probe.txt and reply in character.\n\nDeliver the entire reply exclusively via a single call to the submit_story_output function, passing {\"response\":\"<complete text>\"}. Preserve every format tag or structure requested by the conversation without adding unrequested headers or status boxes. Leave ordinary assistant text outside the tool call empty."},
		},
	}, func(d StreamDelta) {
		if d.ToolEvent != "" {
			toolEvents = append(toolEvents, d.ToolEvent)
		}
	})
	if err != nil {
		t.Fatalf("2-step passthrough Generate failed: %v", err)
	}
	if res.Content != "Read probe: BUILTIN_EXEC_VALUE_42" {
		t.Fatalf("unexpected final content: %q", res.Content)
	}
	if len(toolEvents) == 0 || !strings.Contains(strings.Join(toolEvents, "\n"), "command_execution") {
		t.Fatalf("expected command_execution tool event, got: %+v", toolEvents)
	}
	mu.Lock()
	gotSteps := reqCount
	gotStep2 := step2Raw
	mu.Unlock()
	if gotSteps != 2 {
		t.Fatalf("expected 2 upstream requests (exec_command -> submit_story_output), got %d", gotSteps)
	}
	if !strings.Contains(gotStep2, "BUILTIN_EXEC_VALUE_42") {
		t.Fatalf("expected real exec_command output in step 2 wire payload, got:\n%s", gotStep2)
	}
	if !strings.Contains(gotStep2, "When built-in or external tools") {
		t.Fatalf("expected carrier prompt harmonized for built-in tools, got:\n%s", gotStep2)
	}
}

func TestUnwritableCrossUIDTmpDirSelfHealing(t *testing.T) {
	fallbackParent := t.TempDir()
	fakePrefix := filepath.Join(fallbackParent, "termux-usr")
	fakePrefixTmp := filepath.Join(fakePrefix, "tmp")

	// Simulate Android cross-UID unwritable TMPDIR (e.g. /data/user/0/net.usbbridge.notify/cache)
	lockedParent := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(lockedParent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedParent, 0o700) })
	poisonTmp := filepath.Join(lockedParent, "net.usbbridge.notify", "cache")

	env := []string{
		"TMPDIR=" + poisonTmp,
		"TMP=" + poisonTmp,
		"PREFIX=" + fakePrefix,
		"HOME=" + filepath.Join(fallbackParent, "home"),
	}
	resolved := ResolveWritableTempDirForEnv(env)
	if resolved != fakePrefixTmp {
		t.Fatalf("expected fallback to $PREFIX/tmp (%q), got %q", fakePrefixTmp, resolved)
	}

	t.Setenv("TMPDIR", poisonTmp)
	t.Setenv("TMP", poisonTmp)
	t.Setenv("PREFIX", fakePrefix)
	healed := EnsureWritableTempDir()
	if healed != fakePrefixTmp {
		t.Fatalf("EnsureWritableTempDir() = %q, want %q", healed, fakePrefixTmp)
	}
	if got := os.Getenv("TMPDIR"); got != fakePrefixTmp {
		t.Fatalf("os.Getenv(TMPDIR) = %q, want %q", got, fakePrefixTmp)
	}

	// Verify buildChildEnv also sanitizes poisoned TMPDIR even if process TMPDIR gets poisoned later.
	t.Setenv("TMPDIR", poisonTmp)
	childEnv := buildChildEnv(nil)
	if gotChildTmp := envLookupValue(childEnv, "TMPDIR"); gotChildTmp != fakePrefixTmp {
		t.Fatalf("childEnv TMPDIR = %q, want %q", gotChildTmp, fakePrefixTmp)
	}

	// If real codex is installed, verify passthrough succeeds even when TMPDIR is poisoned.
	realCodex, err := exec.LookPath("codex")
	if err != nil || !supportsCodexAppServer(realCodex) {
		return
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_tmp", "object": "response", "status": "in_progress", "output": []any{}}},
			{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "msg_tmp", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}},
			{"type": "response.output_text.delta", "item_id": "msg_tmp", "output_index": 0, "content_index": 0, "delta": "TMPDIR_HEALED_OK"},
			{"type": "response.completed", "response": map[string]any{"id": "resp_tmp", "object": "response", "status": "completed", "usage": map[string]any{"input_tokens": 10, "output_tokens": 4, "total_tokens": 14}, "output": []any{
				map[string]any{"id": "msg_tmp", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "TMPDIR_HEALED_OK"}}},
			}}},
		}
		for _, ev := range events {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], b)
		}
	}))
	defer upstream.Close()

	res, err := runCodexAppServerPassthrough(
		context.Background(),
		realCodex,
		fallbackParent,
		[]string{
			"PATH=" + os.Getenv("PATH"),
			"TMPDIR=" + poisonTmp,
			"PREFIX=" + fakePrefix,
			"HOME=" + filepath.Join(fallbackParent, "home"),
			"OPENAI_API_KEY=test-key",
			"OPENAI_BASE_URL=" + upstream.URL + "/v1",
		},
		"test-key",
		upstream.URL+"/v1",
		false,
		"gpt-5.4",
		"danger-full-access",
		"",
		GenerateRequest{
			PassthroughMode: true,
			Messages:        []Message{{Role: "user", Content: "ping"}},
		},
		nil,
	)
	if err != nil {
		t.Fatalf("passthrough with poisoned TMPDIR failed: %v", err)
	}
	if res.Content != "TMPDIR_HEALED_OK" {
		t.Fatalf("unexpected passthrough content: %q", res.Content)
	}
}
