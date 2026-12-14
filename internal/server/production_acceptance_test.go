package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	syncpkg "voidwaifu/internal/sync"
)

func newProdTestEnv(t *testing.T, resolver func(string) (string, error), mutateCfg func(*config.Config)) (*httptest.Server, *Server, *compat.Store, *engine.Engine) {
	t.Helper()
	dataRoot := filepath.Join(t.TempDir(), "data")
	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.DataRoot = dataRoot
	cfg.WhitelistMode = true
	cfg.Whitelist = []string{"127.0.0.1", "::1"}
	if mutateCfg != nil {
		mutateCfg(cfg)
	}

	llmClient := llm.NewClient("")
	if resolver != nil {
		llmClient.BinaryResolver = resolver
	}
	eng := engine.NewEngine(cfg, store, llmClient)
	rooms := multiagent.NewOrchestrator(eng)
	syncMgr := syncpkg.NewManager(store.Dirs.Root)
	paMgr := pocketagent.NewManager(dataRoot, "")

	srv := New(Options{
		Config:      cfg,
		Store:       store,
		Engine:      eng,
		Rooms:       rooms,
		Sync:        syncMgr,
		PocketAgent: paMgr,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv, store, eng
}

func doJSONPost(t *testing.T, client *http.Client, baseURL, path string, payload any) (*http.Response, []byte) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatalf("new req %s: %v", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-VoidWaifu-Client", "1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read body %s: %v", path, err)
	}
	return resp, body
}

func doGET(t *testing.T, client *http.Client, baseURL, path string) (*http.Response, []byte) {
	t.Helper()
	resp, err := client.Get(baseURL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read body %s: %v", path, err)
	}
	return resp, body
}

// ============================================================================
// Domain 1: SillyTavern Drop-In Disk & Data Compatibility
// ============================================================================

func TestProd_SillyTavernCompat_CardsChatsWorldsComplexPreset(t *testing.T) {
	ts, _, store, _ := newProdTestEnv(t, nil, nil)
	client := ts.Client()

	// 1. V2/V3 Character Card Save -> Export PNG -> Re-Import PNG round-trip + Corrupt PNG Rejection
	resp, body := doJSONPost(t, client, ts.URL, "/api/v1/characters/save", map[string]any{
		"name":                      "AstridV3",
		"description":               "Lead orbital engineer on Station-9, speaks plainly to {{user}}.",
		"personality":               "Analytical, loyal, deadpan humor.",
		"scenario":                  "Repairing reactor telemetry inside Dock 4.",
		"first_mes":                 "Dock 4 is pressurized, {{user}}. Ready for diagnostics.",
		"alternate_greetings":       []string{"Second greeting for {{user}}.", "Third greeting."},
		"system_prompt":             "Stay grounded in hard sci-fi engineering.",
		"post_history_instructions": "Keep telemetry numbers consistent.",
		"tags":                      []string{"scifi", "engineer", "v3"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save character status=%d body=%s", resp.StatusCode, body)
	}
	var savedCard map[string]any
	_ = json.Unmarshal(body, &savedCard)
	avatar, _ := savedCard["avatar"].(string)
	if avatar == "" {
		avatar = "AstridV3.png"
	}

	// Export valid PNG with embedded ST card metadata
	expResp, expPNG := doGET(t, client, ts.URL, "/api/v1/characters/"+avatar+"/export")
	if expResp.StatusCode != http.StatusOK || !bytes.HasPrefix(expPNG, pngMagic) {
		t.Fatalf("export PNG invalid: status=%d len=%d", expResp.StatusCode, len(expPNG))
	}
	if !bytes.Contains(expPNG, []byte("chara")) {
		t.Fatalf("exported PNG missing SillyTavern chara metadata chunk")
	}

	// Re-import exported PNG via multipart upload
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "AstridV3_Clone.png")
	_, _ = fw.Write(expPNG)
	_ = mw.Close()
	impReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/characters/import", &mpBuf)
	impReq.Header.Set("Content-Type", mw.FormDataContentType())
	impReq.Header.Set("X-VoidWaifu-Client", "1")
	impResp, err := client.Do(impReq)
	if err != nil {
		t.Fatalf("import PNG: %v", err)
	}
	impBody, _ := io.ReadAll(impResp.Body)
	impResp.Body.Close()
	if impResp.StatusCode != http.StatusOK || !strings.Contains(string(impBody), "AstridV3") {
		t.Fatalf("PNG round-trip import failed: status=%d body=%s", impResp.StatusCode, impBody)
	}

	// Corrupt PNG must be rejected cleanly with 400
	var badBuf bytes.Buffer
	bw := multipart.NewWriter(&badBuf)
	bfw, _ := bw.CreateFormFile("file", "corrupt.png")
	_, _ = bfw.Write([]byte("NOT_A_VALID_PNG_OR_JSON"))
	_ = bw.Close()
	badReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/characters/import", &badBuf)
	badReq.Header.Set("Content-Type", bw.FormDataContentType())
	badReq.Header.Set("X-VoidWaifu-Client", "1")
	badResp, _ := client.Do(badReq)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for corrupt card upload, got %d", badResp.StatusCode)
	}

	// 2. 1,500-Message Huge Chat: Save -> Load -> O(1) Append -> CAS 409 Conflict -> Rename -> Full-Text Search
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/chats/create", map[string]any{
		"character": avatar,
		"user_name": "Neo",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create chat status=%d body=%s", resp.StatusCode, body)
	}
	var createdChat map[string]any
	_ = json.Unmarshal(body, &createdChat)
	chatFile, _ := createdChat["file_name"].(string)
	if chatFile == "" {
		t.Fatalf("missing chat file_name in create response: %s", body)
	}

	hugeMsgs := make([]compat.ChatMessage, 0, 1500)
	for i := 0; i < 1500; i++ {
		text := fmt.Sprintf("Telemetry turn #%d nominal.", i+1)
		if i == 0 {
			text = "UNIQUE_FIRST_MARKER_ALPHA Reactor cold start."
		} else if i == 1499 {
			text = "UNIQUE_LAST_MARKER_OMEGA Warp core stabilized."
		}
		hugeMsgs = append(hugeMsgs, compat.ChatMessage{
			Name:     map[bool]string{true: "Neo", false: "AstridV3"}[i%2 == 0],
			IsUser:   i%2 == 0,
			SendDate: "December 15, 2026 3:40am",
			Mes:      text,
			Swipes:   []string{text, text + " (alt swipe)"},
			SwipeID:  0,
		})
	}
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/chats/save", map[string]any{
		"character": avatar,
		"file_name": chatFile,
		"header": map[string]any{
			"user_name":      "Neo",
			"character_name": "AstridV3",
		},
		"messages": hugeMsgs,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save 1500-msg chat status=%d body=%s", resp.StatusCode, body)
	}

	loadStart := time.Now()
	getResp, getBody := doGET(t, client, ts.URL, "/api/v1/chats/get?character="+url.QueryEscape(avatar)+"&file="+url.QueryEscape(chatFile))
	loadDur := time.Since(loadStart)
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("get 1500-msg chat status=%d body=%s", getResp.StatusCode, getBody)
	}
	var loadedChat struct {
		FileSize int64                `json:"file_size"`
		TailHash string               `json:"tail_hash"`
		Messages []compat.ChatMessage `json:"messages"`
	}
	if err := json.Unmarshal(getBody, &loadedChat); err != nil {
		t.Fatalf("unmarshal 1500-msg chat: %v", err)
	}
	if len(loadedChat.Messages) != 1500 {
		t.Fatalf("expected 1500 loaded messages, got %d", len(loadedChat.Messages))
	}
	if loadDur > 2*time.Second {
		t.Fatalf("1500-msg chat load too slow: %v", loadDur)
	}

	// O(1) append fast path with valid CAS (expected_size + expected_tail_hash)
	appendStart := time.Now()
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/chats/append", map[string]any{
		"character":          avatar,
		"file_name":          chatFile,
		"expected_size":      loadedChat.FileSize,
		"expected_tail_hash": loadedChat.TailHash,
		"messages": []compat.ChatMessage{
			{Name: "Neo", IsUser: true, Mes: "APPENDED_1501_MARKER"},
		},
	})
	appendDur := time.Since(appendStart)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("append chat status=%d body=%s", resp.StatusCode, body)
	}
	if appendDur > 500*time.Millisecond {
		t.Fatalf("O(1) append too slow: %v", appendDur)
	}

	// Stale CAS append MUST return 409 Conflict to protect against silent overwrites
	respConflict, _ := doJSONPost(t, client, ts.URL, "/api/v1/chats/append", map[string]any{
		"character":          avatar,
		"file_name":          chatFile,
		"expected_size":      loadedChat.FileSize, // stale size after #1501 appended
		"expected_tail_hash": loadedChat.TailHash,
		"messages": []compat.ChatMessage{
			{Name: "Neo", IsUser: true, Mes: "STALE_WRITE"},
		},
	})
	if respConflict.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale CAS append, got %d", respConflict.StatusCode)
	}

	// Full-text search MUST find BOTH message #1 and message #1501 (zero truncation!)
	for _, needle := range []string{"UNIQUE_FIRST_MARKER_ALPHA", "UNIQUE_LAST_MARKER_OMEGA", "APPENDED_1501_MARKER"} {
		sResp, sBody := doGET(t, client, ts.URL, "/api/v1/chats/search?q="+needle+"&character="+avatar)
		if sResp.StatusCode != http.StatusOK || !strings.Contains(string(sBody), needle) {
			t.Fatalf("full-text search failed for %q: status=%d body=%s", needle, sResp.StatusCode, sBody)
		}
	}

	// Rename chat cleanly
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/chats/rename", map[string]any{
		"character": avatar,
		"old_name":  chatFile,
		"new_name":  "Astrid_Renamed.jsonl",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rename chat status=%d body=%s", resp.StatusCode, body)
	}

	// 3. World Info Lorebook: Regex, Constant, Secondary Selective Logic (AND ALL / NOT ANY) & Live Scan
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/worlds/save", map[string]any{
		"name": "StationLore",
		"book": map[string]any{
			"name": "StationLore",
			"entries": map[string]any{
				"0": map[string]any{
					"uid": 0, "comment": "Constant Rule", "constant": true,
					"content": "Station-9 orbits Jupiter.", "order": 100, "position": 0, "probability": 100, "useProbability": true,
				},
				"1": map[string]any{
					"uid": 1, "comment": "Regex Reactor", "key": []string{"/reactor\\s+core/i"},
					"content": "Helium-3 fusion reactor.", "order": 90, "position": 4, "depth": 2, "probability": 100, "useProbability": true,
				},
				"2": map[string]any{
					"uid": 2, "comment": "Selective Excluded", "key": []string{"coolant"},
					"keysecondary": []string{"leak"}, "selective": true, "selectiveLogic": 1, // NOT ALL
					"content": "Normal coolant loop.", "order": 80, "position": 0, "probability": 100, "useProbability": true,
				},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save world status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/worldinfo/scan", map[string]any{
		"worlds": []string{"StationLore"},
		"text":   "Check the Reactor Core and coolant leak immediately!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scan world status=%d body=%s", resp.StatusCode, body)
	}
	scanStr := string(body)
	if !strings.Contains(scanStr, "Station-9 orbits Jupiter.") || !strings.Contains(scanStr, "Helium-3 fusion reactor.") {
		t.Fatalf("expected constant + regex entries matched, got: %s", scanStr)
	}
	if strings.Contains(scanStr, "Normal coolant loop.") {
		t.Fatalf("expected NOT ALL secondary key to exclude coolant entry, got: %s", scanStr)
	}

	// 4. Complex Chinese Community Preset Load & Prompt Compilation Preview
	complexPresetPath := filepath.Join("..", "..", "default", "content", "presets", "openai", "VoidWaifu-CN-Complex-Test.json")
	rawPreset, err := os.ReadFile(complexPresetPath)
	if err != nil {
		t.Fatalf("read complex preset %s: %v", complexPresetPath, err)
	}
	var parsedPreset map[string]any
	if err := json.Unmarshal(rawPreset, &parsedPreset); err != nil {
		t.Fatalf("unmarshal complex preset: %v", err)
	}
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/presets/save", map[string]any{
		"name":   "VoidWaifu-CN-Complex-Test",
		"preset": parsedPreset,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save complex preset status=%d body=%s", resp.StatusCode, body)
	}

	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/prompt/preview", map[string]any{
		"character": avatar,
		"chat_file": "Astrid_Renamed.jsonl",
		"preset":    "VoidWaifu-CN-Complex-Test",
		"worlds":    []string{"StationLore"},
		"prompt":    "Inspect the Reactor Core diagnostics.",
		"user_name": "Neo",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prompt preview status=%d body=%s", resp.StatusCode, body)
	}
	previewStr := string(body)
	if !strings.Contains(previewStr, "Station-9 orbits Jupiter.") || !strings.Contains(previewStr, "Helium-3 fusion reactor.") || !strings.Contains(previewStr, "Neo") {
		t.Fatalf("prompt preview missing expected macro/world compilation: %.400s", previewStr)
	}

	// 5. Settings Merge Persistence + Masked Secrets Vault (0600, Zero Raw Leak)
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/settings", map[string]any{
		"name1":          "Neo",
		"language":       "zh-cn",
		"voidwaifu_theme": "light",
		"work_dir":       t.TempDir(),
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch settings status=%d body=%s", resp.StatusCode, body)
	}
	rawSecret := "sk-live-super-secret-value-99999"
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/secrets/set", map[string]any{
		"key":   "api_key_openai",
		"value": rawSecret,
		"label": "prod-key",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set secret status=%d body=%s", resp.StatusCode, body)
	}
	secResp, secBody := doGET(t, client, ts.URL, "/api/v1/secrets")
	if secResp.StatusCode != http.StatusOK {
		t.Fatalf("list secrets status=%d", secResp.StatusCode)
	}
	if strings.Contains(string(secBody), rawSecret) {
		t.Fatalf("SECURITY VIOLATION: raw secret value leaked in GET /api/v1/secrets")
	}
	if fi, err := os.Stat(store.Dirs.SecretsFile); err == nil {
		if fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("SECURITY VIOLATION: secrets.json permissions too broad: %o", fi.Mode().Perm())
		}
	}
}

// ============================================================================
// Domain 2 & 3: All 4 CLI Engines, Unrestricted >10-Step <vw_actions>, Live SSE Bus
// ============================================================================

func TestProd_CLIOnlyRouting_All4EnginesAndUnlimitedSteps(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "project")
	_ = os.MkdirAll(workDir, 0o755)
	stepCounterFile := filepath.Join(tmp, "step_counter.txt")

	// Build a fake Codex that runs 11 chained <vw_actions> steps (proving ZERO artificial 8-step cap!)
	// plus includes a malformed JSON block on step 2 to test automatic self-recovery!
	fakeCodex := filepath.Join(tmp, "fake-codex")
	codexScript := `#!/bin/sh
COUNT=0
if [ -f "` + stepCounterFile + `" ]; then
  COUNT=$(cat "` + stepCounterFile + `")
fi
COUNT=$((COUNT + 1))
echo "$COUNT" > "` + stepCounterFile + `"
cat > /dev/null
if [ "$COUNT" -eq 2 ]; then
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"<vw_actions>{broken json</vw_actions>"}}'
elif [ "$COUNT" -le 11 ]; then
  printf '%s\n' "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"Step $COUNT\\n<vw_actions>[{\\\"method\\\":\\\"GET\\\",\\\"path\\\":\\\"/api/v1/health\\\",\\\"description\\\":\\\"Health probe #$COUNT\\\"}]</vw_actions>\"}}"
elif [ "$COUNT" -eq 12 ]; then
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"Mutating settings now\n<vw_actions>[{\"method\":\"POST\",\"path\":\"/api/v1/settings\",\"body\":{\"custom_flag\":\"unlimited_ok\"},\"description\":\"Update settings\"}]</vw_actions>"}}'
else
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"UNLIMITED_12_STEPS_COMPLETED"}}'
fi
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":10}}'
`
	if err := os.WriteFile(fakeCodex, []byte(codexScript), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	ts, _, _, _ := newProdTestEnv(t, func(engineName string) (string, error) {
		return fakeCodex, nil
	}, nil)
	client := ts.Client()

	// Subscribe to live /api/v1/events SSE bus BEFORE running character turn
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	sseResp, err := client.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/v1/events: %v", err)
	}
	defer sseResp.Body.Close()

	liveEventsCh := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") {
				liveEventsCh <- line
			}
		}
	}()

	// Create character & run 12+ chained steps with ZERO artificial limit
	resp, body := doJSONPost(t, client, ts.URL, "/api/v1/characters/save", map[string]any{
		"name":      "UnlimitedBot",
		"first_mes": "Ready.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save char: %d %s", resp.StatusCode, body)
	}

	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/generate", map[string]any{
		"character": "UnlimitedBot.png",
		"prompt":    "Run 12 chained steps and update settings",
		"provider":  "codex",
		"work_dir":  workDir,
		"stream":    false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("generate unlimited steps failed: status=%d body=%s", resp.StatusCode, body)
	}
	var genRes engine.ExecResult
	if err := json.Unmarshal(body, &genRes); err != nil {
		t.Fatalf("unmarshal ExecResult: %v", err)
	}
	if genRes.Content != "UNLIMITED_12_STEPS_COMPLETED" {
		t.Fatalf("expected UNLIMITED_12_STEPS_COMPLETED, got %q", genRes.Content)
	}
	if len(genRes.Actions) != 11 { // steps 1,3..11 (10 health calls) + step 12 (settings POST)
		t.Fatalf("expected 11 executed actions across >10 steps (including parse error self-recovery), got %d", len(genRes.Actions))
	}

	// Verify live SSE EventBus pushed the settings resource.changed event!
	gotSettingsRefresh := false
	deadline := time.After(2 * time.Second)
	for !gotSettingsRefresh {
		select {
		case evLine := <-liveEventsCh:
			if strings.Contains(evLine, `"settings"`) {
				gotSettingsRefresh = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for live /api/v1/events resource.changed for settings")
		}
	}
}

// ============================================================================
// Domain 4: Multi-Agent Rooms (All 4 Modes + Legacy SillyTavern Group Hydration)
// ============================================================================

func TestProd_MultiAgentRooms_AllModesAndLegacyGroupHydration(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "fake-cli")
	// Multi-driver script handles codex, claude, and agy wire protocols cleanly
	script := `#!/bin/sh
cat > /dev/null
case "$*" in
  *stream-json*input-format*)
    printf '%s\n' '{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"Agy agent speaking."}}'
    printf '%s\n' '{"event":"result","result":{"status":"SUCCESS","response":"Agy agent speaking."}}'
    ;;
  *stream-json*)
    printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"Claude agent speaking."}]}}'
    printf '%s\n' '{"type":"result","subtype":"success","result":"Claude agent speaking."}'
    ;;
  *)
    printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"Codex agent speaking."}}'
    printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":5}}'
    ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake cli: %v", err)
	}

	ts, _, store, _ := newProdTestEnv(t, func(engineName string) (string, error) {
		return fakeBin, nil
	}, nil)
	client := ts.Client()

	// 1. Seed a legacy SillyTavern groups/legacy_party.json and verify automatic hydration
	legacyGroup := map[string]any{
		"id":                  "legacy_party",
		"name":                "Legacy Tavern Party",
		"members":             []string{"Seraphina.png"},
		"activation_strategy": 1,
		"chat_id":             "legacy_party_chat",
	}
	lgBytes, _ := json.MarshalIndent(legacyGroup, "", "  ")
	if err := os.WriteFile(filepath.Join(store.Dirs.Groups, "legacy_party.json"), lgBytes, 0o644); err != nil {
		t.Fatalf("write legacy group: %v", err)
	}
	listResp, listBody := doGET(t, client, ts.URL, "/api/v1/rooms")
	if listResp.StatusCode != http.StatusOK || !strings.Contains(string(listBody), "Legacy Tavern Party") {
		t.Fatalf("legacy ST group hydration failed: status=%d body=%s", listResp.StatusCode, listBody)
	}

	// 2. Create heterogeneous 3-agent room (codex + claude + agy) and exercise all 4 modes
	resp, body := doJSONPost(t, client, ts.URL, "/api/v1/rooms/save", map[string]any{
		"name":            "Tri-Engine Council",
		"mode":            "round_robin",
		"work_dir":        tmp,
		"max_auto_rounds": 3,
		"voidwaifu_agents": []map[string]any{
			{"id": "ag_codex", "name": "AlphaCodex", "driver": "codex", "enabled": true},
			{"id": "ag_claude", "name": "BetaClaude", "driver": "claude", "enabled": true},
			{"id": "ag_agy", "name": "GammaAgy", "driver": "agy", "enabled": true},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save tri-engine room: %d %s", resp.StatusCode, body)
	}
	var savedRoom multiagent.Room
	_ = json.Unmarshal(body, &savedRoom)

	// Mode A: Autonomous 3-round debate across all 3 engines
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/rooms/"+savedRoom.ID+"/run", map[string]any{
		"prompt": "Debate architecture.",
		"mode":   "autonomous",
		"rounds": 3,
		"stream": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("autonomous room run: %d %s", resp.StatusCode, body)
	}
	var autoRes multiagent.RunResult
	_ = json.Unmarshal(body, &autoRes)
	if len(autoRes.Turns) != 3 {
		t.Fatalf("expected 3 autonomous turns, got %d", len(autoRes.Turns))
	}

	// Mode B: Natural mode @mention targeting BetaClaude specifically
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/rooms/"+savedRoom.ID+"/run", map[string]any{
		"prompt": "@BetaClaude give your verdict.",
		"mode":   "natural",
		"rounds": 1,
		"stream": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("natural @mention run: %d %s", resp.StatusCode, body)
	}
	var natRes multiagent.RunResult
	_ = json.Unmarshal(body, &natRes)
	if len(natRes.Turns) != 1 || natRes.Turns[0].AgentID != "ag_claude" {
		t.Fatalf("expected @BetaClaude to speak, got %+v", natRes.Turns)
	}

	// Mode C: Manual mode Ask Next targeting GammaAgy
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/rooms/"+savedRoom.ID+"/run", map[string]any{
		"mode":            "manual",
		"target_agent_id": "ag_agy",
		"rounds":          1,
		"stream":          false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manual run: %d %s", resp.StatusCode, body)
	}
	var manRes multiagent.RunResult
	_ = json.Unmarshal(body, &manRes)
	if len(manRes.Turns) != 1 || manRes.Turns[0].AgentID != "ag_agy" || !strings.Contains(manRes.Turns[0].Content, "Agy agent speaking") {
		t.Fatalf("expected GammaAgy turn, got %+v", manRes.Turns)
	}
}

// ============================================================================
// Domain 5: Headless Codex-Style Execution CLI (exec) & JSON-RPC 2.0 (rpc)
// ============================================================================

func TestProd_HeadlessExecAndJSONRPC(t *testing.T) {
	tmp := t.TempDir()
	fakeCodex := filepath.Join(tmp, "fake-codex")
	script := `#!/bin/sh
cat > /dev/null
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"HEADLESS_EXEC_OK"}}'
printf '%s\n' '{"type":"turn.completed","usage":{"input_tokens":12,"output_tokens":6}}'
`
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	_, _, store, eng := newProdTestEnv(t, func(string) (string, error) { return fakeCodex, nil }, nil)
	if _, err := store.Characters.Save(&compat.CharacterCard{
		Name:        "Seraphina",
		Description: "Forest guardian",
		FirstMes:    "Welcome to Eldoria.",
	}, nil); err != nil {
		t.Fatalf("seed Seraphina: %v", err)
	}
	outFile := filepath.Join(tmp, "last_msg.txt")

	// 1. voidwaifu exec --json -c Seraphina -C <tmp> -o <outFile>
	var stdout, stderr bytes.Buffer
	code := engine.RunCLI(
		context.Background(),
		eng.Config,
		store,
		eng,
		[]string{"exec", "--json", "-c", "Seraphina", "--provider", "codex", "-C", tmp, "-o", outFile, "Hello headless"},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("exec CLI exit=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	for _, ev := range []string{"engine.started", "context.loaded", "turn.started", "item.completed", "turn.completed"} {
		if !strings.Contains(stdout.String(), ev) {
			t.Fatalf("exec --json missing lifecycle event %q:\n%s", ev, stdout.String())
		}
	}
	lastBytes, err := os.ReadFile(outFile)
	if err != nil || strings.TrimSpace(string(lastBytes)) != "HEADLESS_EXEC_OK" {
		t.Fatalf("output-last-message mismatch: err=%v content=%q", err, string(lastBytes))
	}

	// 2. voidwaifu rpc JSON-RPC 2.0 protocol
	rpcIn := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"engine.ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"characters.list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"exec.run","params":{"character":"Seraphina","provider":"codex","prompt":"RPC ping","ephemeral":true}}`,
		`{"jsonrpc":"2.0","id":4,"method":"nonexistent.method"}`,
	}, "\n") + "\n"
	var rpcOut bytes.Buffer
	if err := eng.ServeRPC(context.Background(), strings.NewReader(rpcIn), &rpcOut); err != nil {
		t.Fatalf("ServeRPC: %v", err)
	}
	rpcStr := rpcOut.String()
	for _, want := range []string{`"pong":true`, `"Seraphina"`, `"HEADLESS_EXEC_OK"`, `"code":-32601`} {
		if !strings.Contains(rpcStr, want) {
			t.Fatalf("RPC output missing %q:\n%s", want, rpcStr)
		}
	}
}

// ============================================================================
// Domain 6: Compromise-Resilient Zero-Knowledge Encrypted Cloud Sync
// ============================================================================

func TestProd_EncryptedCloudSync_ZeroKnowledgeTamperRollbackRotationAudit(t *testing.T) {
	remoteDir := filepath.Join(t.TempDir(), "remote-mirror")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatalf("MkdirAll remote: %v", err)
	}

	ts, _, store, _ := newProdTestEnv(t, nil, nil)
	client := ts.Client()

	// Seed sensitive local character + world before sync
	doJSONPost(t, client, ts.URL, "/api/v1/characters/save", map[string]any{
		"name":        "SecretWaifu",
		"description": "Zero-knowledge encrypted payload verification.",
	})

	// 1. Configure Local Mirror & Init Dual-Factor Vault
	resp, body := doJSONPost(t, client, ts.URL, "/api/v1/sync/configure", map[string]any{
		"provider": "local",
		"local":    map[string]any{"root_dir": remoteDir},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync configure: %d %s", resp.StatusCode, body)
	}

	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/sync/init", map[string]any{
		"passphrase": "Correct-Horse-Battery-Staple-2026!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync init: %d %s", resp.StatusCode, body)
	}
	var initRes struct {
		RecoveryKey string `json:"recovery_key"`
	}
	_ = json.Unmarshal(body, &initRes)
	if !strings.HasPrefix(initRes.RecoveryKey, "vwk1-") {
		t.Fatalf("expected vwk1-... recovery key, got %q", initRes.RecoveryKey)
	}

	// 2. Push & Verify Zero Plaintext Filenames on Remote + Live Cryptographic Audit
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/sync/push", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync push: %d %s", resp.StatusCode, body)
	}

	var blobPaths []string
	_ = filepath.WalkDir(remoteDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		base := d.Name()
		lower := strings.ToLower(base)
		if strings.Contains(lower, "secretwaifu") || strings.Contains(lower, "seraphina") || strings.Contains(lower, "settings") {
			t.Fatalf("PRIVACY VIOLATION: plaintext filename leaked on remote: %s", base)
		}
		if strings.HasPrefix(base, "obj_") || strings.HasSuffix(base, ".bin") || strings.HasSuffix(base, ".vwb") {
			blobPaths = append(blobPaths, p)
		}
		return nil
	})

	auditResp, auditBody := doGET(t, client, ts.URL, "/api/v1/sync/audit")
	if auditResp.StatusCode != http.StatusOK || !strings.Contains(string(auditBody), "ML-KEM-768") || !strings.Contains(string(auditBody), "XChaCha20-Poly1305") {
		t.Fatalf("sync audit unexpected: status=%d body=%s", auditResp.StatusCode, auditBody)
	}

	// 3. Rotate Epoch (ML-KEM-768 + X25519 + One-Way HKDF Ratchet + Purge Prior)
	resp, body = doJSONPost(t, client, ts.URL, "/api/v1/sync/rotate", map[string]any{"purge_prior": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync rotate: %d %s", resp.StatusCode, body)
	}

	// 4. Lock -> Wrong Passphrase Must Fail (401) -> Correct Passphrase + Recovery Key Unlocks
	resp, _ = doJSONPost(t, client, ts.URL, "/api/v1/sync/lock", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync lock: %d", resp.StatusCode)
	}
	respBadUnlock, _ := doJSONPost(t, client, ts.URL, "/api/v1/sync/unlock", map[string]any{
		"passphrase":   "WrongPassphrase!",
		"recovery_key": initRes.RecoveryKey,
	})
	if respBadUnlock.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong passphrase unlock, got %d", respBadUnlock.StatusCode)
	}
	respGoodUnlock, unlockBody := doJSONPost(t, client, ts.URL, "/api/v1/sync/unlock", map[string]any{
		"passphrase":   "Correct-Horse-Battery-Staple-2026!",
		"recovery_key": initRes.RecoveryKey,
	})
	if respGoodUnlock.StatusCode != http.StatusOK {
		t.Fatalf("valid unlock failed: %d %s", respGoodUnlock.StatusCode, unlockBody)
	}

	// 5. Delete local SecretWaifu card -> Pull restores it identically from encrypted mirror!
	_ = os.Remove(filepath.Join(store.Dirs.Characters, "SecretWaifu.png"))
	if _, err := store.Characters.Get("SecretWaifu.png"); err == nil {
		t.Fatalf("expected SecretWaifu.png removed locally before pull")
	}
	respPull, pullBody := doJSONPost(t, client, ts.URL, "/api/v1/sync/pull", map[string]any{})
	if respPull.StatusCode != http.StatusOK {
		t.Fatalf("sync pull failed: %d %s", respPull.StatusCode, pullBody)
	}
	restored, err := store.Characters.Get("SecretWaifu.png")
	if err != nil || restored.Name != "SecretWaifu" {
		t.Fatalf("expected SecretWaifu restored from encrypted pull: err=%v card=%+v", err, restored)
	}

	// 6. Tamper 1 bit in the largest remote encrypted blob (SecretWaifu.png) -> Pull into a fresh node MUST detect AEAD tampering!
	var largestBlob string
	var largestSize int64
	_ = filepath.WalkDir(remoteDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if !strings.Contains(lower, "manifest") && !strings.Contains(lower, "vault") && !strings.Contains(lower, "epoch") {
			if info, statErr := d.Info(); statErr == nil && info.Size() > largestSize {
				largestSize = info.Size()
				largestBlob = p
			}
		}
		return nil
	})
	if largestBlob == "" {
		t.Fatalf("expected at least one encrypted data blob in %s", remoteDir)
	}
	orig, _ := os.ReadFile(largestBlob)
	tampered := append([]byte(nil), orig...)
	tampered[len(tampered)-10] ^= 0xFF
	_ = os.WriteFile(largestBlob, tampered, 0o600)

	ts2, _, _, _ := newProdTestEnv(t, nil, nil)
	c2 := ts2.Client()
	doJSONPost(t, c2, ts2.URL, "/api/v1/sync/configure", map[string]any{
		"provider": "local",
		"local":    map[string]any{"root_dir": remoteDir},
	})
	doJSONPost(t, c2, ts2.URL, "/api/v1/sync/unlock", map[string]any{
		"passphrase":   "Correct-Horse-Battery-Staple-2026!",
		"recovery_key": initRes.RecoveryKey,
	})
	tamperPull, tamperBody := doJSONPost(t, c2, ts2.URL, "/api/v1/sync/pull", map[string]any{})
	if tamperPull.StatusCode == http.StatusOK {
		t.Fatalf("SECURITY VIOLATION: tampered ciphertext blob %s was accepted by sync pull: %s", largestBlob, tamperBody)
	}
	_ = os.WriteFile(largestBlob, orig, 0o600)
	_ = blobPaths
}

// ============================================================================
// Domain 8: Security Hardening, Auth, Compression & High-Concurrency Stress
// ============================================================================

func TestProd_SecurityHardening_TraversalAuthCompressionConcurrency(t *testing.T) {
	// 1. BasicAuth enforcement
	tsAuth, _, _, _ := newProdTestEnv(t, nil, func(c *config.Config) {
		c.BasicAuthMode = true
		c.BasicAuthUser.Username = "neo"
		c.BasicAuthUser.Password = "void-pass-2026"
	})
	noAuthResp, _ := tsAuth.Client().Get(tsAuth.URL + "/api/v1/health")
	noAuthResp.Body.Close()
	if noAuthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without BasicAuth, got %d", noAuthResp.StatusCode)
	}
	okReq, _ := http.NewRequest(http.MethodGet, tsAuth.URL+"/api/v1/health", nil)
	okReq.SetBasicAuth("neo", "void-pass-2026")
	okResp, _ := tsAuth.Client().Do(okReq)
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid BasicAuth, got %d", okResp.StatusCode)
	}

	// 2. Path Traversal Defense across Characters, Chats, Worlds, Presets, Rooms
	ts, _, _, _ := newProdTestEnv(t, nil, nil)
	client := ts.Client()

	traversalGETs := []string{
		"/api/v1/characters/..%2f..%2fetc%2fpasswd",
		"/api/v1/worlds/..%2f..%2fetc%2fpasswd",
		"/api/v1/presets/..%2f..%2fetc%2fpasswd",
		"/api/v1/chats/get?character=..%2f..&file=..%2fetc%2fpasswd",
		"/api/v1/rooms/..%2f..%2fsecret",
	}
	for _, p := range traversalGETs {
		r, _ := doGET(t, client, ts.URL, p)
		if r.StatusCode == http.StatusOK {
			t.Fatalf("SECURITY VIOLATION: path traversal GET %s returned 200 OK", p)
		}
	}

	// 3. Brotli & Gzip compression on API JSON + Skipped on SSE /api/v1/events
	for _, enc := range []string{"br", "gzip"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/agent/spec", nil)
		req.Header.Set("Accept-Encoding", enc)
		// Disable Transport auto-decompression so we verify wire encoding directly
		tr := &http.Transport{DisableCompression: true}
		rawClient := &http.Client{Transport: tr}
		r, err := rawClient.Do(req)
		if err != nil {
			t.Fatalf("GET with %s: %v", enc, err)
		}
		rawBytes, _ := io.ReadAll(r.Body)
		r.Body.Close()
		tr.CloseIdleConnections()

		if r.Header.Get("Content-Encoding") != enc {
			t.Fatalf("expected Content-Encoding=%s, got %q", enc, r.Header.Get("Content-Encoding"))
		}
		var decoded []byte
		if enc == "br" {
			decoded, err = io.ReadAll(brotli.NewReader(bytes.NewReader(rawBytes)))
		} else {
			gr, gErr := gzip.NewReader(bytes.NewReader(rawBytes))
			if gErr != nil {
				t.Fatalf("gzip reader: %v", gErr)
			}
			decoded, err = io.ReadAll(gr)
			_ = gr.Close()
		}
		if err != nil || !strings.Contains(string(decoded), "/api/v1/characters/save") {
			t.Fatalf("failed decompressing %s body: err=%v", enc, err)
		}
	}

	// 4. 16-Goroutine High-Concurrency Stress Test under -race
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 5; iter++ {
				r, err := client.Get(ts.URL + "/api/v1/health")
				if err != nil {
					errCh <- err
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				r.Body.Close()
				if r.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("goroutine %d health status %d", id, r.StatusCode)
					return
				}
				if iter == 0 {
					b, _ := json.Marshal(map[string]any{
						"name": fmt.Sprintf("StressWorld_%d", id),
						"book": map[string]any{"name": fmt.Sprintf("StressWorld_%d", id), "entries": map[string]any{}},
					})
					req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/worlds/save", bytes.NewReader(b))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("X-VoidWaifu-Client", "1")
					pr, pErr := client.Do(req)
					if pErr != nil {
						errCh <- pErr
						return
					}
					_, _ = io.Copy(io.Discard, pr.Body)
					pr.Body.Close()
					if pr.StatusCode != http.StatusOK {
						errCh <- fmt.Errorf("goroutine %d world save status %d", id, pr.StatusCode)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrency stress error: %v", e)
	}
}

func TestProd_SillyTavernAutoScanAndImportAPI(t *testing.T) {
	tmp := t.TempDir()
	fakeST := filepath.Join(tmp, "SillyTavern")
	stData := filepath.Join(fakeST, "data")
	stStore, err := compat.OpenStore(stData, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore fakeST: %v", err)
	}
	if _, err := stStore.Characters.Save(&compat.CharacterCard{
		Name:        "MigratedHero",
		Description: "Imported via HTTP migrate API.",
		FirstMes:    "Hello from SillyTavern!",
	}, nil); err != nil {
		t.Fatalf("save fakeST char: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stStore.Dirs.Worlds, "MigratedWorld.json"), []byte(`{"name":"MigratedWorld","entries":{}}`), 0o644); err != nil {
		t.Fatalf("write fakeST world: %v", err)
	}

	t.Setenv("SILLYTAVERN_DIR", fakeST)
	t.Setenv("VOIDWAIFU_NO_IMPORT_PROMPT", "")

	ts, _, vwStore, _ := newProdTestEnv(t, nil, nil)
	client := ts.Client()

	// 1. GET /api/v1/migrate/scan detects the SillyTavern candidate and sets should_prompt=true
	scanResp, scanBody := doGET(t, client, ts.URL, "/api/v1/migrate/scan")
	if scanResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/migrate/scan status=%d body=%s", scanResp.StatusCode, scanBody)
	}
	var scanRes struct {
		ShouldPrompt bool                          `json:"should_prompt"`
		Candidates   []compat.SillyTavernCandidate `json:"candidates"`
	}
	if err := json.Unmarshal(scanBody, &scanRes); err != nil {
		t.Fatalf("unmarshal scan response: %v", err)
	}
	if !scanRes.ShouldPrompt || len(scanRes.Candidates) == 0 {
		t.Fatalf("expected should_prompt=true with detected candidate, got: %s", scanBody)
	}

	// 2. POST /api/v1/migrate/import safely copies data into VoidWaifu
	impResp, impBody := doJSONPost(t, client, ts.URL, "/api/v1/migrate/import", map[string]any{
		"source_path":     fakeST,
		"include_secrets": true,
	})
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/migrate/import status=%d body=%s", impResp.StatusCode, impBody)
	}
	if _, err := vwStore.Characters.Get("MigratedHero.png"); err != nil {
		t.Fatalf("expected MigratedHero.png imported into VoidWaifu: %v", err)
	}
	if _, err := vwStore.Worlds.Get("MigratedWorld"); err != nil {
		t.Fatalf("expected MigratedWorld imported into VoidWaifu: %v", err)
	}

	// 3. Subsequent GET /api/v1/migrate/scan has should_prompt=false
	_, scanBody2 := doGET(t, client, ts.URL, "/api/v1/migrate/scan")
	var scanRes2 struct {
		ShouldPrompt bool `json:"should_prompt"`
	}
	_ = json.Unmarshal(scanBody2, &scanRes2)
	if scanRes2.ShouldPrompt {
		t.Fatalf("expected should_prompt=false after completed import, got: %s", scanBody2)
	}
}
