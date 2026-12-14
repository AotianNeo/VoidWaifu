package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	syncpkg "voidwaifu/internal/sync"
)

func newTestServer(t *testing.T) (*httptest.Server, *compat.Store) {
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

	llmClient := llm.NewClient("")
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
	return ts, store
}

func TestServerSecurityHeadersEmbeddedUIAndCoreAPIs(t *testing.T) {
	ts, _ := newTestServer(t)
	client := ts.Client()

	// 1. Embedded Web UI & security headers + ETag 304
	resp, err := client.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "VoidWaifu") {
		t.Fatalf("expected VoidWaifu in embedded index.html")
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing X-Content-Type-Options: nosniff")
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("missing X-Frame-Options: DENY")
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("unexpected CSP: %s", resp.Header.Get("Content-Security-Policy"))
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag on embedded index.html")
	}
	req304, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req304.Header.Set("If-None-Match", etag)
	resp304, err := client.Do(req304)
	if err != nil {
		t.Fatalf("GET / If-None-Match: %v", err)
	}
	resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", resp304.StatusCode)
	}

	// 2. Method allow-list blocks PUT/DELETE
	reqDel, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/health", nil)
	respDel, _ := client.Do(reqDel)
	respDel.Body.Close()
	if respDel.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on DELETE, got %d", respDel.StatusCode)
	}

	// 3. CSRF guard rejects cross-origin POST without X-VoidWaifu-Client
	reqCSRF, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/settings", bytes.NewBufferString(`{"name1":"Evil"}`))
	reqCSRF.Header.Set("Content-Type", "application/json")
	reqCSRF.Header.Set("Origin", "https://evil.example.invalid")
	respCSRF, _ := client.Do(reqCSRF)
	respCSRF.Body.Close()
	if respCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin CSRF POST, got %d", respCSRF.StatusCode)
	}

	// 4. GET /api/v1/engines confirms CLI-only routing (direct_http: false)
	respEng, err := client.Get(ts.URL + "/api/v1/engines")
	if err != nil {
		t.Fatalf("GET /api/v1/engines: %v", err)
	}
	var engPayload map[string]any
	_ = json.NewDecoder(respEng.Body).Decode(&engPayload)
	respEng.Body.Close()
	if engPayload["cli_only"] != true || engPayload["direct_http"] != false {
		t.Fatalf("unexpected engines payload: %+v", engPayload)
	}
	routing := engPayload["routing"].(map[string]any)
	if routing["openai"] != "codex" || routing["anthropic"] != "claude" {
		t.Fatalf("unexpected routing table: %+v", routing)
	}

	// 5. Multi-Agent Rooms CRUD via HTTP API
	postJSON := func(path string, payload any) *http.Response {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-VoidWaifu-Client", "1")
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return r
	}

	respRoom := postJSON("/api/v1/rooms/save", map[string]any{
		"name": "API Council",
		"mode": "round_robin",
		"voidwaifu_agents": []map[string]any{
			{"name": "Codex", "driver": "codex", "enabled": true},
			{"name": "Claude", "driver": "claude", "enabled": true},
		},
	})
	var savedRoom multiagent.Room
	_ = json.NewDecoder(respRoom.Body).Decode(&savedRoom)
	respRoom.Body.Close()
	if respRoom.StatusCode != http.StatusOK || savedRoom.ID == "" {
		t.Fatalf("save room failed: status=%d room=%+v", respRoom.StatusCode, savedRoom)
	}

	// 6. Sync status & PocketAgent status endpoints respond cleanly
	for _, ep := range []string{"/api/v1/sync/status", "/api/v1/pocketagent/status", "/api/v1/rooms"} {
		r, err := client.Get(ts.URL + ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d", ep, r.StatusCode)
		}
	}
}

func TestCharacterAndRoomLocalCommandsAndAPIControl(t *testing.T) {
	tmp := t.TempDir()
	dataRoot := filepath.Join(tmp, "data")
	workDir := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("MkdirAll workDir: %v", err)
	}

	step1Path := filepath.Join(tmp, "step1.jsonl")
	step2Path := filepath.Join(tmp, "step2.jsonl")
	capturedDirPath := filepath.Join(tmp, "captured_cwd.txt")
	capturedArgsPath := filepath.Join(tmp, "captured_args.txt")

	actionsJSON := `[{"method":"POST","path":"/api/v1/worlds/save","description":"Create Cyberpunk lorebook","body":{"name":"NeonCity","book":{"name":"NeonCity","entries":{"0":{"uid":0,"key":["neon"],"content":"Underground relay"}}}}}]`
	s1 := strings.Join([]string{
		`{"type":"item.started","item":{"type":"command_execution","command":"go test ./..."}}`,
		`{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"main.go","kind":"update"}]}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"Checking repo and creating lorebook...\n<vw_actions>` + strings.ReplaceAll(actionsJSON, `"`, `\"`) + `</vw_actions>"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":50,"output_tokens":30}}`,
	}, "\n") + "\n"
	s2 := strings.Join([]string{
		`{"type":"item.completed","item":{"type":"agent_message","text":"LOCAL_CMD_AND_API_OK"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":40,"output_tokens":20}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(step1Path, []byte(s1), 0o644); err != nil {
		t.Fatalf("write step1: %v", err)
	}
	if err := os.WriteFile(step2Path, []byte(s2), 0o644); err != nil {
		t.Fatalf("write step2: %v", err)
	}

	fakeCodex := filepath.Join(tmp, "fake-codex")
	script := "#!/bin/sh\n" +
		"pwd > \"" + capturedDirPath + "\"\n" +
		"printf \"%s\" \"$*\" > \"" + capturedArgsPath + "\"\n" +
		"INPUT=\"$(cat)\"\n" +
		"if printf \"%s\" \"$INPUT\" | grep -q \"status_code\"; then\n" +
		"  cat \"" + step2Path + "\"\n" +
		"else\n" +
		"  cat \"" + step1Path + "\"\n" +
		"fi\n"
	if err := os.WriteFile(fakeCodex, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake codex: %v", err)
	}

	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.DataRoot = dataRoot
	cfg.WhitelistMode = true
	cfg.Whitelist = []string{"127.0.0.1", "::1"}

	llmClient := llm.NewClient("")
	llmClient.BinaryResolver = func(engineName string) (string, error) {
		return fakeCodex, nil
	}
	eng := engine.NewEngine(cfg, store, llmClient)
	rooms := multiagent.NewOrchestrator(eng)
	srv := New(Options{
		Config:      cfg,
		Store:       store,
		Engine:      eng,
		Rooms:       rooms,
		Sync:        syncpkg.NewManager(store.Dirs.Root),
		PocketAgent: pocketagent.NewManager(dataRoot, ""),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := ts.Client()

	postJSON := func(path string, payload any) *http.Response {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-VoidWaifu-Client", "1")
		r, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return r
	}

	// Create a character card first.
	respChar := postJSON("/api/v1/characters/save", map[string]any{
		"name":        "Zero",
		"description": "Pragmatic systems hacker",
		"first_mes":   "Ready.",
	})
	var savedChar map[string]any
	_ = json.NewDecoder(respChar.Body).Decode(&savedChar)
	respChar.Body.Close()
	if respChar.StatusCode != http.StatusOK {
		t.Fatalf("save character failed: status=%d", respChar.StatusCode)
	}
	avatar, _ := savedChar["avatar"].(string)
	if avatar == "" {
		avatar = "Zero.png"
	}

	// 1. Run normal character chat via SSE POST /api/v1/generate (default sandbox = danger-full-access)
	respGen := postJSON("/api/v1/generate", map[string]any{
		"character": avatar,
		"prompt":    "Run go test and create NeonCity world info",
		"provider":  "codex",
		"work_dir":  workDir,
		"stream":    true,
	})
	genBodyBytes, _ := io.ReadAll(respGen.Body)
	respGen.Body.Close()
	genBody := string(genBodyBytes)
	if respGen.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/generate status=%d body=%s", respGen.StatusCode, genBody)
	}
	for _, want := range []string{"tool_event", "event: action.started", "event: action.completed", "LOCAL_CMD_AND_API_OK"} {
		if !strings.Contains(genBody, want) {
			t.Fatalf("expected %q in generate SSE stream, got:\n%s", want, genBody)
		}
	}

	// Verify fake codex ran inside workDir with danger-full-access by default.
	cwdRaw, _ := os.ReadFile(capturedDirPath)
	argsRaw, _ := os.ReadFile(capturedArgsPath)
	realWorkDir, _ := filepath.EvalSymlinks(workDir)
	realCaptured, _ := filepath.EvalSymlinks(strings.TrimSpace(string(cwdRaw)))
	if realCaptured != realWorkDir {
		t.Fatalf("expected CLI cwd %q, got %q", realWorkDir, realCaptured)
	}
	if !strings.Contains(string(argsRaw), "danger-full-access") {
		t.Fatalf("expected danger-full-access sandbox by default, got args: %s", string(argsRaw))
	}

	// Verify World Info book was created live by the character's <vw_actions>.
	if _, err := store.Worlds.Get("NeonCity"); err != nil {
		t.Fatalf("expected NeonCity World Info created by character action: %v", err)
	}

	// 2. Run Multi-Agent Room SSE through full liveBroadcastMiddleware (verifies statusRecorder.Flush())
	respRoom := postJSON("/api/v1/rooms/save", map[string]any{
		"name":     "Dev Room",
		"mode":     "round_robin",
		"work_dir": workDir,
		"voidwaifu_agents": []map[string]any{
			{"name": "Zero", "driver": "codex", "character": avatar, "enabled": true},
		},
	})
	var savedRoom multiagent.Room
	_ = json.NewDecoder(respRoom.Body).Decode(&savedRoom)
	respRoom.Body.Close()
	if respRoom.StatusCode != http.StatusOK || savedRoom.ID == "" {
		t.Fatalf("save room failed: status=%d", respRoom.StatusCode)
	}

	respRun := postJSON("/api/v1/rooms/"+savedRoom.ID+"/run", map[string]any{
		"prompt": "Check repo status",
		"rounds": 1,
		"stream": true,
	})
	runBodyBytes, _ := io.ReadAll(respRun.Body)
	respRun.Body.Close()
	runBody := string(runBodyBytes)
	if respRun.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/rooms/%s/run status=%d body=%s", savedRoom.ID, respRun.StatusCode, runBody)
	}
	for _, want := range []string{"event: agent.delta", "tool_event", "event: agent.action.completed", "LOCAL_CMD_AND_API_OK"} {
		if !strings.Contains(runBody, want) {
			t.Fatalf("expected %q in room SSE stream, got:\n%s", want, runBody)
		}
	}
}
