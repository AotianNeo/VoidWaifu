package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/llm"
)

func setupTestEngine(t *testing.T) (*Engine, *compat.Store) {
	t.Helper()
	dataRoot := filepath.Join(t.TempDir(), "data")
	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// Copy complex Chinese-community preset into temp store directly from repo default/content
	repoPreset := filepath.Join("..", "..", "default", "content", "presets", "openai", "VoidWaifu-CN-Complex-Test.json")
	if raw, err := os.ReadFile(repoPreset); err == nil {
		_ = compat.WriteFileAtomic(filepath.Join(store.Dirs.OpenAISettings, "VoidWaifu-CN-Complex-Test.json"), raw, 0o644)
	}
	repoChar := filepath.Join("..", "..", "default", "content", "default_Seraphina.png")
	if raw, err := os.ReadFile(repoChar); err == nil {
		_ = compat.WriteFileAtomic(filepath.Join(store.Dirs.Characters, "Seraphina.png"), raw, 0o644)
	}
	repoWorld := filepath.Join("..", "..", "default", "content", "Eldoria.json")
	if raw, err := os.ReadFile(repoWorld); err == nil {
		_ = compat.WriteFileAtomic(filepath.Join(store.Dirs.Worlds, "Eldoria.json"), raw, 0o644)
	}

	cfg := config.DefaultConfig()
	cfg.DataRoot = dataRoot
	client := llm.NewClient("")
	return NewEngine(cfg, store, client), store
}

func TestComplexCNPresetMultiDepthPromptBuild(t *testing.T) {
	eng, _ := setupTestEngine(t)

	// Build a multi-turn history so @D4, @D2, @D1, @D0 injections all land at distinct depths
	history := []compat.ChatMessage{
		{Name: "Seraphina", IsUser: false, Mes: "Welcome to the forest glade of Eldoria."},
		{Name: "User", IsUser: true, Mes: "Tell me about Eldoria."},
		{Name: "Seraphina", IsUser: false, Mes: "It is a sanctuary warded against Shadowfangs."},
		{Name: "User", IsUser: true, Mes: "Where did the Shadowfangs come from?"},
		{Name: "Seraphina", IsUser: false, Mes: "From the corrupted northern ridges."},
		{Name: "User", IsUser: true, Mes: "Are we safe tonight?"},
	}

	preset, err := eng.Store.Presets.GetOpenAI("VoidWaifu-CN-Complex-Test")
	if err != nil {
		t.Fatalf("GetOpenAI(VoidWaifu-CN-Complex-Test): %v", err)
	}
	char, err := eng.Store.Characters.Get("Seraphina.png")
	if err != nil {
		t.Fatalf("Characters.Get(Seraphina): %v", err)
	}
	world, err := eng.Store.Worlds.Get("Eldoria")
	if err != nil {
		t.Fatalf("Worlds.Get(Eldoria): %v", err)
	}

	res := BuildPrompt(PromptBuildRequest{
		Character:        char,
		UserName:         "Neo",
		Persona:          "A quant systems engineer wandering Eldoria.",
		Preset:           preset,
		Worlds:           []*compat.WorldInfoBook{world},
		History:          history,
		UserMessage:      "Let us inspect the Eldoria ward stones against the Shadowfangs.",
		MaxContext:       preset.MaxContext,
		MaxTokens:        preset.MaxTokens,
		WorldScanDepth:   4,
		WorldTokenBudget: 4000,
	})

	if len(res.MatchedWorlds) < 2 {
		t.Fatalf("expected >=2 World Info matches (eldoria + shadowfang), got %d", len(res.MatchedWorlds))
	}

	var combined strings.Builder
	for _, m := range res.Messages {
		combined.WriteString(m.Role + ":" + m.Content + "\n")
	}
	full := combined.String()

	for _, needle := range []string{
		"@D4",
		"@D2",
		"@D1",
		"@D0",
		"<thinking>",
		"<status>",
		"Neo",
		"Seraphina",
		"Shadowfang",
	} {
		if !strings.Contains(full, needle) {
			t.Errorf("expected assembled complex preset prompt to contain %q", needle)
		}
	}

	// Disabled optional toggles must NOT appear
	if strings.Contains(full, "慢热推进规则") || strings.Contains(full, "悬疑博弈规则") {
		t.Errorf("disabled preset modules should not be injected into prompt")
	}
}

func TestRunTurnViaCodexStubAndRPCStreaming(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test skipped on Windows")
	}
	eng, store := setupTestEngine(t)

	stubPath := filepath.Join(t.TempDir(), "fake-codex")
	stubScript := `#!/bin/sh
cat >/dev/null
printf '%s\n' '{"type":"thread.started","thread_id":"thr_e2e"}'
printf '%s\n' '{"type":"item.updated","item":{"type":"reasoning","text":"Checking Eldoria lore."}}'
printf '%s\n' '{"type":"item.updated","item":{"type":"agent_message","text":"The glade wards "}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"The glade wards hold firm tonight."}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":120,"output_tokens":18}}'
`
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	eng.LLM.BinaryResolver = func(engine string) (string, error) {
		return stubPath, nil
	}

	var events []Event
	outLast := filepath.Join(t.TempDir(), "last.txt")
	res, err := eng.RunTurn(context.Background(), ExecOptions{
		Character:         "Seraphina",
		Preset:            "VoidWaifu-CN-Complex-Test",
		Worlds:            []string{"Eldoria"},
		Provider:          "openai",
		Prompt:            "Check the Eldoria ward stones.",
		OutputLastMessage: outLast,
	}, func(ev Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
	if res.RoutedVia != "codex" {
		t.Fatalf("RoutedVia = %q, want codex", res.RoutedVia)
	}
	if !res.Saved || res.ChatFile == "" {
		t.Fatalf("expected chat to be saved to .jsonl, got %+v", res)
	}
	if res.Content != "The glade wards hold firm tonight." {
		t.Fatalf("Content = %q", res.Content)
	}
	lastBytes, err := os.ReadFile(outLast)
	if err != nil || string(lastBytes) != res.Content {
		t.Fatalf("output-last-message mismatch: %q (%v)", string(lastBytes), err)
	}

	// Verify persisted .jsonl chat has greeting + user + assistant messages
	loaded, err := store.Chats.GetChat("Seraphina.png", res.ChatFile)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if len(loaded.Messages) < 2 {
		t.Fatalf("expected saved messages in .jsonl, got %d", len(loaded.Messages))
	}

	// Verify JSON-RPC 2.0 daemon handles engine.ping, prompt.build, and streaming exec.run
	rpcInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"engine.ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"exec.run","params":{"character":"Seraphina","provider":"openai","prompt":"Ping via RPC","ephemeral":true}}`,
	}, "\n") + "\n"

	var rpcOut bytes.Buffer
	if err := eng.ServeRPC(context.Background(), strings.NewReader(rpcInput), &rpcOut); err != nil {
		t.Fatalf("ServeRPC failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(rpcOut.String()), "\n")
	var gotPing, gotExecEvent, gotExecResult bool
	for _, line := range lines {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("invalid JSON-RPC line %q: %v", line, err)
		}
		if frame["method"] == "exec/event" {
			gotExecEvent = true
		}
		if id, ok := frame["id"].(float64); ok {
			if int(id) == 1 && frame["result"] != nil {
				gotPing = true
			}
			if int(id) == 2 && frame["result"] != nil {
				gotExecResult = true
			}
		}
	}
	if !gotPing || !gotExecEvent || !gotExecResult {
		t.Fatalf("RPC verification incomplete: ping=%v event=%v result=%v\noutput:\n%s", gotPing, gotExecEvent, gotExecResult, rpcOut.String())
	}
}

func TestResolveConnectionIsolatesDirectCLIProfilesFromPresetAndSettingsPollution(t *testing.T) {
	eng, store := setupTestEngine(t)

	// Simulate SillyTavern-imported settings with dead local proxy URLs and stale provider-specific models.
	if _, err := store.Presets.PatchSettings(map[string]any{
		"provider": "codex",
		"model":    "",
		"base_url": "",
		"oai_settings": map[string]any{
			"chat_completion_source": "codex",
			"custom_url":             "http://127.0.0.1:2048/v1",
			"reverse_proxy":          "http://127.0.0.1:8317/v1",
			"openai_model":           "gpt-4-turbo",
			"claude_model":           "claude-opus-4-6",
			"google_model":           "gemini-3.5-flash",
			"custom_model":           "gemini-4-neon",
		},
	}); err != nil {
		t.Fatalf("PatchSettings: %v", err)
	}
	if err := store.Secrets.Set("api_key_custom", "sk-stale-custom-secret", "custom"); err != nil {
		t.Fatalf("Secrets.Set: %v", err)
	}

	// Simulate a community SillyTavern preset that hardcodes custom provider, model, and reverse proxy.
	preset := &compat.OpenAIPreset{
		Name:                 "Community-Complex-Preset",
		ChatCompletionSource: "custom",
		CustomModel:          "gemini-4-neon",
		CustomURL:            "http://127.0.0.1:2048/v1",
		OpenAIModel:          "gpt-4-turbo",
		ClaudeModel:          "claude-opus-4-6",
		GoogleModel:          "gemini-3.5-flash",
		Raw: map[string]any{
			"reverse_proxy": "http://127.0.0.1:9999/v1",
		},
	}

	// 1. Active user setting ("codex") must win over preset.ChatCompletionSource ("custom")
	// and must not inherit custom_model, reverse_proxy, custom_url, or api_key_custom.
	prov, baseURL, model, apiKey := eng.ResolveConnection(ExecOptions{}, preset)
	if prov != "codex" {
		t.Fatalf("provider = %q, want codex (settings must take priority over preset)", prov)
	}
	if baseURL != "" {
		t.Fatalf("baseURL = %q, want empty for direct codex CLI", baseURL)
	}
	if model != "" {
		t.Fatalf("model = %q, want empty so codex uses its native config.toml default", model)
	}
	if apiKey != "" {
		t.Fatalf("apiKey = %q, want empty for direct codex CLI", apiKey)
	}

	// 2. Switching explicitly to agy-cli / claude-cli / grok-cli must stay equally isolated.
	for _, direct := range []string{"agy-cli", "claude-cli", "grok-cli"} {
		p, u, m, k := eng.ResolveConnection(ExecOptions{Provider: direct}, preset)
		if p != direct {
			t.Errorf("provider(%s) = %q, want %q", direct, p, direct)
		}
		if u != "" {
			t.Errorf("baseURL(%s) = %q, want empty", direct, u)
		}
		if m != "" {
			t.Errorf("model(%s) = %q, want empty (must not leak %q)", direct, m, preset.CustomModel)
		}
		if k != "" {
			t.Errorf("apiKey(%s) = %q, want empty", direct, k)
		}
	}

	// 3. Explicit custom provider still honors settings custom_url, custom_model, and api_key_custom.
	p, u, m, k := eng.ResolveConnection(ExecOptions{Provider: "custom"}, preset)
	if p != "custom" || u != "http://127.0.0.1:2048/v1" || m != "gemini-4-neon" || k != "sk-stale-custom-secret" {
		t.Fatalf("custom resolution mismatch: provider=%q url=%q model=%q key=%q", p, u, m, k)
	}

	// 4. Explicit provider-scoped codex_model in settings is honored when set.
	if _, err := store.Presets.PatchSettings(map[string]any{
		"oai_settings": map[string]any{
			"chat_completion_source": "codex",
			"codex_model":            "deepseek-flash",
		},
	}); err != nil {
		t.Fatalf("PatchSettings codex_model: %v", err)
	}
	_, _, m, _ = eng.ResolveConnection(ExecOptions{}, preset)
	if m != "deepseek-flash" {
		t.Fatalf("codex_model = %q, want deepseek-flash", m)
	}
}
