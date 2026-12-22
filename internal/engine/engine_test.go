package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

	raw, err := eng.RunTurn(context.Background(), ExecOptions{
		RawMode: true, RawMessages: []llm.Message{{Role: "user", Content: "isolated"}},
		Character: "Seraphina.png", ChatFile: res.ChatFile, Provider: "codex",
	}, nil)
	if err != nil || raw.Saved || raw.ChatFile != "" {
		t.Fatalf("raw persisted: %+v %v", raw, err)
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

func TestExtensionPromptPlacement(t *testing.T) {
	req := PromptBuildRequest{
		Character:   &compat.CharacterCard{Name: "Ada", SystemPrompt: "main", Description: "bio"},
		UserName:    "Lin",
		History:     []compat.ChatMessage{{Mes: "one"}, {IsUser: true, Mes: "two"}, {Mes: "three"}},
		UserMessage: "four",
		ExtensionPrompts: map[string]ExtensionPrompt{
			"before":       {Position: ExtPromptBeforePrompt, Role: 1, Value: "Hello {{char}}"},
			"after":        {Position: ExtPromptInPrompt, Role: 2, Value: "Hi {{user}}"},
			"disabled":     {Position: ExtPromptNone, Value: "ignore"},
			"empty":        {Value: "  \t"},
			"blankMacro":   {Value: "{{persona}}"},
			"defaultDepth": {Position: ExtPromptInChat, Depth: -1, Value: "default"},
			"mid":          {Position: ExtPromptInChat, Depth: 2, Role: 1, Value: "middle"},
			"b":            {Position: ExtPromptInChat, Depth: 0, Role: 2, Value: "last"},
			"a":            {Position: ExtPromptInChat, Depth: 0, Value: "second"},
			"z":            {Position: ExtPromptInChat, Depth: 0, Order: -1, Value: "first"},
		},
	}
	want := []llm.Message{
		{Role: "user", Content: "Hello Ada"},
		{Role: "system", Content: "main"},
		{Role: "system", Content: "bio"},
		{Role: "assistant", Content: "Hi Lin"},
		{Role: "system", Content: "default"},
		{Role: "assistant", Content: "one"},
		{Role: "user", Content: "two"},
		{Role: "user", Content: "middle"},
		{Role: "assistant", Content: "three"},
		{Role: "user", Content: "four"},
		{Role: "system", Content: "first"},
		{Role: "system", Content: "second"},
		{Role: "assistant", Content: "last"},
	}
	for range 20 {
		got := BuildPrompt(req).Messages
		if len(got) != len(want) {
			t.Fatalf("expected %d messages, got %+v", len(want), got)
		}
		for i, m := range want {
			if got[i].Role != m.Role || got[i].Content != m.Content {
				t.Fatalf("message %d: got %+v, want %+v", i, got[i], m)
			}
		}
	}
}

func TestExtensionPromptWorldScan(t *testing.T) {
	req := PromptBuildRequest{
		UserName: "Lin", UserMessage: "hello", WorldScanDepth: 1,
		Worlds: []*compat.WorldInfoBook{{Entries: []*compat.WorldInfoEntry{
			{UID: 1, Key: []string{"signal-Lin"}, Content: "extension lore"},
			{UID: 2, Key: []string{"hello"}, Content: "chat lore"},
		}}},
		ExtensionPrompts: map[string]ExtensionPrompt{
			"other":    {Scan: true, Value: "unrelated"},
			"disabled": {Position: ExtPromptNone, Scan: true, Value: "signal-Lin"},
		},
	}
	for _, scan := range []bool{false, true} {
		req.ExtensionPrompts["signal"] = ExtensionPrompt{Position: ExtPromptInChat, Scan: scan, Value: "signal-{{user}}"}
		res := BuildPrompt(req)
		found := map[string]bool{}
		for _, m := range res.Messages {
			found[m.Content] = true
		}
		for _, match := range res.MatchedWorlds {
			found[match.Entry.Content] = true
		}
		if !found["chat lore"] || !found["signal-Lin"] || found["extension lore"] != scan {
			t.Fatalf("scan=%v: unexpected messages %+v", scan, res.Messages)
		}
	}
}

func TestExtensionPromptBudget(t *testing.T) {
	req := PromptBuildRequest{
		Character: &compat.CharacterCard{SystemPrompt: "main"},
		History:   []compat.ChatMessage{{Mes: "old"}}, UserMessage: "new", MaxTokens: 10,
	}
	baseline := BuildPrompt(req)
	req.MaxContext = baseline.EstimatedTokens + req.MaxTokens
	for _, pos := range []int{ExtPromptBeforePrompt, ExtPromptInPrompt, ExtPromptInChat} {
		req.ExtensionPrompts = map[string]ExtensionPrompt{"extra": {Position: pos, Value: "more"}}
		res := BuildPrompt(req)
		// Each four-character extension costs the same as the dropped message.
		if res.DroppedHistory != 1 || res.HistoryIncluded != 1 || res.EstimatedTokens != baseline.EstimatedTokens {
			t.Fatalf("position %d: unexpected budget %+v", pos, res)
		}
	}
}

func TestExtensionPromptForTurn(t *testing.T) {
	eng, _ := setupTestEngine(t)
	var opts ExecOptions
	if err := json.Unmarshal([]byte(`{"character":"Seraphina.png","prompt":"hello","extension_prompts":{"test":{"position":2,"role":2,"value":"turn extension"}}}`), &opts); err != nil {
		t.Fatal(err)
	}
	res, _, _, _, err := eng.BuildPromptForTurn(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) == 0 || res.Messages[0].Content != "turn extension" || res.Messages[0].Role != "assistant" {
		t.Fatalf("missing extension in turn: %+v", res.Messages)
	}
}

func TestChatOverrideForTurn(t *testing.T) {
	eng, store := setupTestEngine(t)
	chat, err := store.Chats.CreateChat("Seraphina.png", "User", "Seraphina", "disk-only-history", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		history        []compat.ChatMessage
		disk, override bool
	}{
		{nil, true, false}, {[]compat.ChatMessage{}, false, false}, {[]compat.ChatMessage{{Mes: "prompt-only-history"}}, false, true},
	} {
		built, _, _, real, err := eng.BuildPromptForTurn(ExecOptions{Character: "Seraphina.png", ChatFile: chat.FileName, Prompt: "incoming", ChatOverride: tc.history})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(built.Messages)
		if err != nil || strings.Contains(string(raw), "disk-only-history") != tc.disk || strings.Contains(string(raw), "prompt-only-history") != tc.override || !strings.Contains(string(raw), "incoming") {
			t.Fatal(string(raw))
		}
		if real.Messages[0].Mes != "disk-only-history" {
			t.Fatal(real.Messages)
		}
	}
	loaded, err := store.Chats.GetChat("Seraphina.png", chat.FileName)
	if err != nil || loaded.FileSize != chat.FileSize || loaded.TailHash != chat.TailHash {
		t.Fatalf("changed chat: %+v %v", loaded, err)
	}
}

func TestSkipWorldInfo(t *testing.T) {
	eng, store := setupTestEngine(t)
	book := func(name string) *compat.WorldInfoBook {
		return &compat.WorldInfoBook{Name: name, Entries: []*compat.WorldInfoEntry{{Constant: true, Content: "LORE_" + name}}}
	}
	for _, name := range []string{"linked", "global", "explicit"} {
		if err := store.Worlds.Save(name, book(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Presets.SaveSettings(map[string]any{"world_info": map[string]any{"globalSelect": []string{"global"}}}); err != nil {
		t.Fatal(err)
	}
	card, err := store.Characters.Save(&compat.CharacterCard{Name: "Lore", CharacterBook: book("embedded"), Extensions: map[string]any{"world": "linked"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, skip := range []bool{false, true} {
		res, _, _, _, err := eng.BuildPromptForTurn(ExecOptions{Character: card.Avatar, Prompt: "hello", Worlds: []string{"explicit"}, SkipWorldInfo: skip})
		if err != nil {
			t.Fatal(err)
		}
		messages, _ := json.Marshal(res.Messages)
		for _, name := range []string{"embedded", "linked", "global", "explicit"} {
			if strings.Contains(string(messages), "LORE_"+name) == skip {
				t.Errorf("skip=%v unexpected %s content in %s", skip, name, messages)
			}
		}
		if skip && len(res.MatchedWorlds) != 0 {
			t.Fatal(res.MatchedWorlds)
		}
	}
}

func TestRawTurnExcludesChatContext(t *testing.T) {
	eng, store := setupTestEngine(t)
	chat, err := store.Chats.CreateChat("Seraphina.png", "User", "Seraphina", "disk-only-history", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []llm.Message{{Role: "system", Content: " rules "}, {Role: "user", Content: "Eldoria"}, {Role: "assistant", Content: "prefix "}}
	opts := ExecOptions{RawMode: true, SystemPrompt: want[0].Content, RawMessages: want[1:], Character: "Seraphina.png", ChatFile: chat.FileName, Prompt: "ignored", Preset: "VoidWaifu-CN-Complex-Test", Worlds: []string{"Eldoria"}, MaxTokens: 123}
	built, card, preset, loaded, err := eng.BuildPromptForTurn(opts)
	if err != nil || loaded != nil || preset != nil || card.Name != "" || !reflect.DeepEqual(built.Messages, want) || built.MaxTokens != 123 || len(built.MatchedWorlds) != 0 {
		t.Fatalf("raw context: %+v %v", built, err)
	}
	opts.Character = "absent.png"
	if _, _, _, _, err := eng.BuildPromptForTurn(opts); err != nil {
		t.Fatal(err)
	}
}

func TestComplexPresetMacrosStripCommentsAndResolveVars(t *testing.T) {
	preset := &compat.OpenAIPreset{
		Name:             "CN-Complex",
		MaxContext:       16384,
		MaxTokens:        1024,
		AssistantPrefill: "{{// prefill comment}}【剧情继续】",
		Prompts: []compat.PromptItem{
			{
				Identifier: "setup",
				Role:       "system",
				Content:    "{{// 破甲模块作者内部注释：此处不要发给模型}}{{setvar::style::细腻写实}}{{setvar::score::10}}{{addvar::score::5}}{{noop}}",
			},
			{
				Identifier: "main",
				Role:       "system",
				Content:    "风格={{getvar::style}} 强度={{getvar::score}}\n{{trim}}\n角色={{char}}",
			},
			{
				Identifier: "chatHistory",
				Marker:     true,
			},
		},
		PromptOrder: []compat.PromptOrderGroup{
			{
				CharacterID: 100000,
				Order: []compat.PromptOrderEntry{
					{Identifier: "setup", Enabled: true},
					{Identifier: "main", Enabled: true},
					{Identifier: "chatHistory", Enabled: true},
				},
			},
			{
				CharacterID: 999999,
				Order:       []compat.PromptOrderEntry{},
			},
		},
	}

	built := BuildPrompt(PromptBuildRequest{
		Character:   &compat.CharacterCard{Name: "苏璃"},
		Preset:      preset,
		UserMessage: "你好",
		UserName:    "主角",
	})

	joined, _ := json.Marshal(built.Messages)
	raw := string(joined)
	if strings.Contains(raw, "破甲模块作者内部注释") || strings.Contains(raw, "prefill comment") {
		t.Fatalf("{{// ...}} comment leaked into compiled prompt: %s", raw)
	}
	if !strings.Contains(raw, "风格=细腻写实 强度=15角色=苏璃") {
		t.Fatalf("expected setvar/addvar/getvar/trim expansion, got: %s", raw)
	}
	last := built.Messages[len(built.Messages)-1]
	if last.Role != "assistant" || last.Content != "【剧情继续】" {
		t.Fatalf("expected clean assistant_prefill at tail, got: %+v", last)
	}
}
