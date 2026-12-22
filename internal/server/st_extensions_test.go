package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	"voidwaifu/internal/stplugins"
	syncpkg "voidwaifu/internal/sync"
)

func TestSillyTavernExtensionsAndServerPluginsHTTP(t *testing.T) {
	tmp := t.TempDir()
	dataRoot := filepath.Join(tmp, "data")
	pluginsDir := filepath.Join(tmp, "plugins")
	if err := os.MkdirAll(pluginsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll pluginsDir: %v", err)
	}

	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := store.Characters.Save(&compat.CharacterCard{
		Name:        "TestChar",
		Description: "A test character",
		FirstMes:    "Hello!",
	}, nil); err != nil {
		t.Fatalf("save test character: %v", err)
	}

	// Install a local third-party browser extension directly in user extensions dir.
	extDir := filepath.Join(store.Dirs.Extensions, "sample-ext")
	if err := os.MkdirAll(filepath.Join(extDir, ".git"), 0o755); err != nil {
		t.Fatalf("MkdirAll extDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "manifest.json"), []byte(`{"display_name":"Sample Ext","js":"index.js","css":"style.css","version":"1.2.3","author":"Test","loading_order":10}`), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "index.js"), []byte(`export const loaded = true;`), 0o644); err != nil {
		t.Fatalf("write index.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "style.css"), []byte(`.sample-ext { color: red; }`), 0o644); err != nil {
		t.Fatalf("write style.css: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extDir, ".git", "config"), []byte(`[core]`), 0o644); err != nil {
		t.Fatalf("write .git/config: %v", err)
	}

	// Create a real SillyTavern Node.js server plugin in pluginsDir.
	serverPluginCode := `
export const info = { id: 'echo-plugin', name: 'Echo Plugin', description: 'Integration test plugin' };
export async function init(router) {
  router.get('/ping', (req, res) => res.json({ ok: true, query: req.query.q || '' }));
  router.put('/items/:id', (req, res) => res.json({ method: 'PUT', id: req.params.id, body: req.body }));
  router.delete('/items/:id', (req, res) => res.status(200).json({ deleted: req.params.id }));
}
export async function exit() {}
`
	if err := os.WriteFile(filepath.Join(pluginsDir, "echo-plugin.mjs"), []byte(serverPluginCode), 0o644); err != nil {
		t.Fatalf("write server plugin: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataRoot = dataRoot
	cfg.ExtensionsEnabled = true
	cfg.EnableServerPlugins = false
	cfg.ServerPluginsDir = pluginsDir
	cfg.WhitelistMode = true
	cfg.Whitelist = []string{"127.0.0.1", "::1"}

	llmClient := llm.NewClient("")
	eng := engine.NewEngine(cfg, store, llmClient)
	srv := New(Options{
		Config:      cfg,
		Store:       store,
		Engine:      eng,
		Rooms:       multiagent.NewOrchestrator(eng),
		Sync:        syncpkg.NewManager(store.Dirs.Root),
		PocketAgent: pocketagent.NewManager(dataRoot, ""),
	})
	t.Cleanup(func() { _ = srv.Close() })

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := ts.Client()

	postJSON := func(method, urlPath string, payload any) *http.Response {
		var body io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+urlPath, body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-VoidWaifu-Client", "1")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, urlPath, err)
		}
		return resp
	}

	// 1. Discover extensions via ST-compatible GET /api/extensions/discover
	resp, err := client.Get(ts.URL + "/api/extensions/discover")
	if err != nil {
		t.Fatalf("GET /api/extensions/discover: %v", err)
	}
	var discovered []stplugins.DiscoveredExtension
	_ = json.NewDecoder(resp.Body).Decode(&discovered)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(discovered) != 1 || discovered[0].Name != "third-party/sample-ext" {
		t.Fatalf("unexpected discover response: status=%d items=%+v", resp.StatusCode, discovered)
	}

	// 2. Serve extension JS/CSS assets and strictly block .git & traversal
	respJS, err := client.Get(ts.URL + "/scripts/extensions/third-party/sample-ext/index.js")
	if err != nil {
		t.Fatalf("GET extension js: %v", err)
	}
	jsBytes, _ := io.ReadAll(respJS.Body)
	respJS.Body.Close()
	if respJS.StatusCode != http.StatusOK || !strings.Contains(string(jsBytes), "loaded = true") {
		t.Fatalf("expected extension JS 200, got %d body=%s", respJS.StatusCode, string(jsBytes))
	}
	if !strings.Contains(respJS.Header.Get("Content-Type"), "javascript") {
		t.Fatalf("expected javascript Content-Type, got %q", respJS.Header.Get("Content-Type"))
	}

	respGit, err := client.Get(ts.URL + "/scripts/extensions/third-party/sample-ext/.git/config")
	if err != nil {
		t.Fatalf("GET extension .git/config: %v", err)
	}
	respGit.Body.Close()
	if respGit.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for .git/config, got %d", respGit.StatusCode)
	}

	// 2b. Embedded SillyTavern ES Module shims serve cleanly with JS MIME type
	for _, shimPath := range []string{
		"/script.js",
		"/lib.js",
		"/scripts/extensions.js",
		"/scripts/st-context.js",
		"/scripts/events.js",
		"/scripts/slash-commands/SlashCommandParser.js",
	} {
		respShim, err := client.Get(ts.URL + shimPath)
		if err != nil {
			t.Fatalf("GET shim %s: %v", shimPath, err)
		}
		shimBody, _ := io.ReadAll(respShim.Body)
		respShim.Body.Close()
		if respShim.StatusCode != http.StatusOK || len(shimBody) == 0 {
			t.Fatalf("expected 200 non-empty JS for %s, got %d len=%d", shimPath, respShim.StatusCode, len(shimBody))
		}
		if !strings.Contains(respShim.Header.Get("Content-Type"), "javascript") {
			t.Fatalf("expected javascript Content-Type for %s, got %q", shimPath, respShim.Header.Get("Content-Type"))
		}
	}

	// 3. Legacy ST shims: /csrf-token & /api/settings/get & /api/settings/save
	respCSRF, err := client.Get(ts.URL + "/csrf-token")
	if err != nil {
		t.Fatalf("GET /csrf-token: %v", err)
	}
	var csrfObj map[string]string
	_ = json.NewDecoder(respCSRF.Body).Decode(&csrfObj)
	respCSRF.Body.Close()
	if respCSRF.StatusCode != http.StatusOK || csrfObj["token"] == "" {
		t.Fatalf("unexpected /csrf-token: status=%d obj=%+v", respCSRF.StatusCode, csrfObj)
	}

	respSave := postJSON(http.MethodPost, "/api/settings/save", map[string]any{
		"extension_settings": map[string]any{
			"sample-ext": map[string]any{"enabled": true},
		},
	})
	respSave.Body.Close()
	if respSave.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings/save status=%d", respSave.StatusCode)
	}

	status := postJSON(http.MethodPost, "/api/backends/chat-completions/status", map[string]any{"chat_completion_source": "openai"})
	var catalog struct {
		Data []llm.ModelInfo `json:"data"`
	}
	err = json.NewDecoder(status.Body).Decode(&catalog)
	status.Body.Close()
	if status.StatusCode != http.StatusOK || err != nil || catalog.Data == nil {
		t.Fatalf("model catalog status=%d err=%v data=%v", status.StatusCode, err, catalog.Data)
	}
	if err := os.WriteFile(filepath.Join(store.Dirs.UserAvatars, "persona.png"), []byte("fixture"), 0644); err != nil {
		t.Fatal(err)
	}
	avatars := postJSON(http.MethodPost, "/api/avatars/get", map[string]any{})
	var names []string
	err = json.NewDecoder(avatars.Body).Decode(&names)
	avatars.Body.Close()
	if err != nil || !reflect.DeepEqual(names, []string{"persona.png"}) {
		t.Fatalf("avatar names %v err=%v", names, err)
	}

	respGet := postJSON(http.MethodPost, "/api/settings/get", map[string]any{})
	var getObj map[string]any
	_ = json.NewDecoder(respGet.Body).Decode(&getObj)
	respGet.Body.Close()
	if respGet.StatusCode != http.StatusOK || !strings.Contains(getObj["settings"].(string), "sample-ext") {
		t.Fatalf("POST /api/settings/get failed: status=%d body=%+v", respGet.StatusCode, getObj)
	}

	chat, err := store.Chats.CreateChat("TestChar.png", "User", "TestChar", "history marker", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []llm.Message{{Role: "system", Content: "rules"}, {Role: "user", Content: "question"}, {Role: "assistant", Content: "answer"}}
	raw := postJSON(http.MethodPost, "/api/v1/prompt/preview", map[string]any{
		"raw_mode": true, "raw_messages": want, "character": "TestChar.png", "chat_file": chat.FileName,
	})
	var preview engine.PromptBuildResult
	err = json.NewDecoder(raw.Body).Decode(&preview)
	raw.Body.Close()
	if err != nil || raw.StatusCode != 200 || !reflect.DeepEqual(preview.Messages, want) {
		t.Fatalf("raw preview: %+v %v", preview, err)
	}

	// 4. Prompt preview forwards SillyTavern extension_prompts into compiled messages
	respPrev := postJSON(http.MethodPost, "/api/v1/prompt/preview", map[string]any{
		"character": "TestChar.png",
		"prompt":    "Hello",
		"extension_prompts": map[string]any{
			"my_ext_note": map[string]any{
				"value":    "EXT_INJECTED_MARKER_991",
				"position": 1,
				"depth":    0,
				"role":     0,
			},
		},
	})
	prevBytes, _ := io.ReadAll(respPrev.Body)
	respPrev.Body.Close()
	if respPrev.StatusCode != http.StatusOK || !strings.Contains(string(prevBytes), "EXT_INJECTED_MARKER_991") {
		t.Fatalf("prompt preview missing extension_prompts: status=%d body=%s", respPrev.StatusCode, string(prevBytes))
	}

	// 5. Server plugins sidecar toggle + full GET/PUT/DELETE proxy (when Node is installed)
	if _, err := exec.LookPath("node"); err == nil {
		// Disabled by default -> 503
		respOff, err := client.Get(ts.URL + "/api/plugins/echo-plugin/ping")
		if err != nil {
			t.Fatalf("GET disabled plugin: %v", err)
		}
		respOff.Body.Close()
		if respOff.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when server plugins disabled, got %d", respOff.StatusCode)
		}

		// Enable server plugins live via API
		respOn := postJSON(http.MethodPost, "/api/v1/server-plugins/toggle", map[string]any{"enabled": true})
		onBytes, _ := io.ReadAll(respOn.Body)
		respOn.Body.Close()
		if respOn.StatusCode != http.StatusOK || !strings.Contains(string(onBytes), "echo-plugin") {
			t.Fatalf("toggle server plugins on failed: status=%d body=%s", respOn.StatusCode, string(onBytes))
		}

		// GET /api/plugins/echo-plugin/ping?q=hello
		respPing, err := client.Get(ts.URL + "/api/plugins/echo-plugin/ping?q=hello")
		if err != nil {
			t.Fatalf("GET plugin ping: %v", err)
		}
		pingBytes, _ := io.ReadAll(respPing.Body)
		respPing.Body.Close()
		if respPing.StatusCode != http.StatusOK || !strings.Contains(string(pingBytes), `"query":"hello"`) {
			t.Fatalf("plugin GET failed: status=%d body=%s", respPing.StatusCode, string(pingBytes))
		}

		// PUT /api/plugins/echo-plugin/items/42 (verifies SecurityHeaders permits PUT for /api/plugins/*)
		respPut := postJSON(http.MethodPut, "/api/plugins/echo-plugin/items/42", map[string]any{"name": "widget"})
		putBytes, _ := io.ReadAll(respPut.Body)
		respPut.Body.Close()
		if respPut.StatusCode != http.StatusOK || !strings.Contains(string(putBytes), `"id":"42"`) || !strings.Contains(string(putBytes), `"widget"`) {
			t.Fatalf("plugin PUT failed: status=%d body=%s", respPut.StatusCode, string(putBytes))
		}

		// DELETE /api/plugins/echo-plugin/items/42
		respDel := postJSON(http.MethodDelete, "/api/plugins/echo-plugin/items/42", nil)
		delBytes, _ := io.ReadAll(respDel.Body)
		respDel.Body.Close()
		if respDel.StatusCode != http.StatusOK || !strings.Contains(string(delBytes), `"deleted":"42"`) {
			t.Fatalf("plugin DELETE failed: status=%d body=%s", respDel.StatusCode, string(delBytes))
		}

		// Toggle off cleanly
		respOffToggle := postJSON(http.MethodPost, "/api/v1/server-plugins/toggle", map[string]any{"enabled": false})
		respOffToggle.Body.Close()
		if respOffToggle.StatusCode != http.StatusOK {
			t.Fatalf("toggle server plugins off failed: status=%d", respOffToggle.StatusCode)
		}
	}
}

func TestSTChatWrites(t *testing.T) {
	store, err := compat.OpenStore(t.TempDir(), compat.DefaultUserHandle)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&Server{store: store}).registerSillyTavernCompatRoutes(mux)
	post := func(path, body string, status int) {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		CSRFGuard(mux).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	dir, err := store.Chats.ChatDirForCharacter("Alice.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.jsonl")
	read := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	body := "{ \"mes\":\"one\", \"unknown\":42 }\r\n{\"mes\":\"two\"}"
	if err := os.WriteFile(path, []byte(`{"user_name":"U","other":true,"chat_metadata":{"old":true}}`+"\r\n"+body), 0644); err != nil {
		t.Fatal(err)
	}
	post("/api/v1/chats/metadata", `{"character":"Alice.png","file_name":"test","chat_metadata":{"new":true}}`, 200)
	before := read()
	header, after, _ := strings.Cut(before, "\r\n")
	if after != body || !strings.Contains(header, `"chat_metadata":{"new":true}`) || !strings.Contains(header, `"other":true`) {
		t.Fatal(before)
	}
	post("/api/v1/chats/metadata", `{"character":"Alice.png","file_name":"../test","chat_metadata":{}}`, 400)
	const prefix = `{"ch_name":"Alice","file_name":"test","chat":[`
	const valid = `{"user_name":"U"},{"mes":"ok"},`
	for _, bad := range []string{"", "null", `{"chat_metadata":[]}`, `{"create_date":{}}`, valid + "null", valid + "42", valid + `{}`, valid + `{"mes":false}`, valid + `{"mes":"x","extra":[]}`, valid + `{"mes":"x","swipe_id":"bad"}`} {
		post("/api/chats/save", prefix+bad+"]}", 400)
		if read() != before {
			t.Fatalf("chat changed for %s", bad)
		}
	}
	post("/api/chats/save", prefix+valid+`{"mes":"x","swipe_id":"1","extra":{"key":true}}]}`, 200)
	if !strings.Contains(read(), `"swipe_id":1`) {
		t.Fatal(read())
	}
}

func TestSTGlobalVariableDeletion(t *testing.T) {
	root := t.TempDir()
	for _, value := range []string{`{"temp":"yes"}`, `{}`} {
		store, err := compat.OpenStore(root, compat.DefaultUserHandle)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		(&Server{store: store}).handleSTSettingsSave(w, httptest.NewRequest("POST", "/api/settings/save", strings.NewReader(`{"extension_settings":{"variables":{"global":`+value+`}}}`)))
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		reopened, err := compat.OpenStore(root, compat.DefaultUserHandle)
		if err != nil {
			t.Fatal(err)
		}
		settings, err := reopened.Presets.GetSettings()
		if err != nil {
			t.Fatal(err)
		}
		globals := settings["extension_settings"].(map[string]any)["variables"].(map[string]any)["global"]
		got, err := json.Marshal(globals)
		if err != nil || string(got) != value {
			t.Fatalf("got %s want %s", got, value)
		}
	}
}

func TestSTExtensionSnapshotAndPartialPatch(t *testing.T) {
	root := t.TempDir()
	store, err := compat.OpenStore(root, compat.DefaultUserHandle)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"keep", "remove"} {
		if _, err := store.Presets.PatchSettings(map[string]any{"unrelated": true, "extension_settings": map[string]any{"my_ext": map[string]any{key: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(n int) {
		t.Helper()
		reopened, err := compat.OpenStore(root, compat.DefaultUserHandle)
		if err != nil {
			t.Fatal(err)
		}
		settings, err := reopened.Presets.GetSettings()
		if err != nil {
			t.Fatal(err)
		}
		ext := settings["extension_settings"].(map[string]any)["my_ext"].(map[string]any)
		if len(ext) != n || ext["keep"] != true || settings["unrelated"] != true {
			t.Fatal(ext)
		}
	}
	check(2)
	w := httptest.NewRecorder()
	(&Server{store: store}).handleSTSettingsSave(w, httptest.NewRequest("POST", "/api/settings/save", strings.NewReader(`{"extension_settings":{"my_ext":{"keep":true}}}`)))
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	check(1)
}
