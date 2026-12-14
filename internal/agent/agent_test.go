package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
)

func writeFakeCodexScript(t *testing.T, scriptBody string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test skipped on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+scriptBody+"\n"), 0o755); err != nil {
		t.Fatalf("write fake codex script: %v", err)
	}
	return path
}

func TestAgentSpecContainsCoreCapabilities(t *testing.T) {
	spec := BuildAPISpec()

	if spec.App != "VoidWaifu" {
		t.Fatalf("spec.App = %q, want VoidWaifu", spec.App)
	}
	if spec.BasePath != "/api/v1" {
		t.Fatalf("spec.BasePath = %q, want /api/v1", spec.BasePath)
	}
	if spec.Version == "" {
		t.Fatalf("spec.Version must not be empty")
	}

	requiredEndpoints := []string{
		"GET /api/v1/characters",
		"GET /api/v1/characters/{avatar}",
		"POST /api/v1/characters/save",
		"POST /api/v1/characters/delete",
		"GET /api/v1/worldinfo",
		"GET /api/v1/worldinfo/{name}",
		"POST /api/v1/worldinfo/save",
		"POST /api/v1/worldinfo/delete",
		"POST /api/v1/worldinfo/scan",
		"GET /api/v1/settings",
		"POST /api/v1/settings",
		"GET /api/v1/chats?character={avatar}",
		"GET /api/v1/chats/get?character={avatar}&file={file_name}",
		"POST /api/v1/chats/create",
		"POST /api/v1/chats/append",
		"POST /api/v1/chats/delete",
		"GET /api/v1/chats/search?q={query}",
		"GET /api/v1/presets",
		"GET /api/v1/presets/openai/{name}",
		"POST /api/v1/presets/openai/save",
		"POST /api/v1/presets/openai/delete",
		"GET /api/v1/rooms",
		"POST /api/v1/rooms/save",
		"POST /api/v1/rooms/delete",
		"GET /api/v1/rooms/{id}/messages",
		"POST /api/v1/rooms/{id}/clear",
		"GET /api/v1/engines",
		"GET /api/v1/sync/status",
		"GET /api/v1/sync/audit",
		"GET /api/v1/pocketagent/status",
		"GET /api/v1/pocketagent/config",
		"POST /api/v1/pocketagent/init",
		"POST /api/v1/pocketagent/start",
		"POST /api/v1/pocketagent/stop",
	}

	epSet := make(map[string]EndpointDoc, len(spec.Endpoints))
	for _, ep := range spec.Endpoints {
		epSet[ep.Method+" "+ep.Path] = ep
	}
	for _, req := range requiredEndpoints {
		if _, ok := epSet[req]; !ok {
			t.Errorf("BuildAPISpec missing required endpoint %q", req)
		}
	}

	requiredUI := []string{
		"navigate",
		"select_character",
		"select_room",
		"select_world",
		"select_preset",
		"set_theme",
		"set_language",
	}
	uiSet := make(map[string]UIActionDoc, len(spec.UIActions))
	for _, ua := range spec.UIActions {
		uiSet[ua.Type] = ua
	}
	for _, req := range requiredUI {
		doc, ok := uiSet[req]
		if !ok {
			t.Errorf("BuildAPISpec missing required UI action %q", req)
			continue
		}
		if len(doc.Params) == 0 {
			t.Errorf("UI action %q has empty params schema", req)
		}
	}

	promptText := FormatSpecForPrompt()
	for _, needle := range []string{
		"VoidWaifu",
		"/api/v1/characters/save",
		"/api/v1/worldinfo/save",
		"/api/v1/settings",
		"/api/v1/rooms/save",
		"select_character",
		"set_theme",
	} {
		if !strings.Contains(promptText, needle) {
			t.Errorf("FormatSpecForPrompt missing %q", needle)
		}
	}
}

func TestAgentActionPathValidationUnrestrictedAPI(t *testing.T) {
	invalidCases := []struct {
		name   string
		method string
		path   string
	}{
		{"external http scheme", "GET", "http://evil.example/api/v1/characters"},
		{"external https scheme", "POST", "https://evil.example/api/v1/settings"},
		{"protocol relative host", "GET", "//evil.example/api/v1/characters"},
		{"control char crlf", "GET", "/api/v1/characters\r\nX-Injected: 1"},
		{"method DELETE", "DELETE", "/api/v1/characters/test.png"},
		{"empty method", "", "/api/v1/characters"},
		{"non api root", "GET", "/"},
		{"bare api v1", "GET", "/api/v1/"},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := ValidateActionPath(tc.method, tc.path); err == nil {
				t.Errorf("ValidateActionPath(%q, %q) = nil, want validation error", tc.method, tc.path)
			}
		})
	}

	// ALL VoidWaifu /api/v1/* endpoints are unrestricted for the local Coding & Control Agent.
	allowedCases := []struct {
		method string
		path   string
	}{
		{"GET", "/api/v1/characters"},
		{"GET", "/api/v1/characters/Seraphina.png"},
		{"POST", "/api/v1/characters/save"},
		{"GET", "/api/v1/secrets"},
		{"POST", "/api/v1/secrets"},
		{"POST", "/api/v1/secrets/delete"},
		{"POST", "/api/v1/sync/init"},
		{"POST", "/api/v1/sync/unlock"},
		{"POST", "/api/v1/sync/sync"},
		{"POST", "/api/v1/generate"},
		{"POST", "/api/v1/rooms/room_1/run"},
		{"GET", "/api/v1/agent/spec"},
		{"POST", "/api/v1/agent/run"},
		{"GET", "/api/v1/chats?character=Seraphina.png"},
		{"POST", "/api/v1/worldinfo/save"},
		{"POST", "/api/v1/settings"},
		{"POST", "/api/v1/rooms/save"},
		{"POST", "/api/v1/pocketagent/start"},
	}

	for _, tc := range allowedCases {
		if err := ValidateActionPath(tc.method, tc.path); err != nil {
			t.Errorf("ValidateActionPath(%q, %q) returned unexpected error: %v", tc.method, tc.path, err)
		}
	}

	for _, validUI := range []string{"navigate", "select_character", "select_room", "select_world", "select_preset", "set_theme", "set_language"} {
		if err := ValidateUIAction(validUI); err != nil {
			t.Errorf("ValidateUIAction(%q) failed: %v", validUI, err)
		}
	}
}

func TestEventBusFanOutAndSlowSubscriberNonBlocking(t *testing.T) {
	bus := NewEventBus()

	fastCh, cancelFast := bus.Subscribe()
	defer cancelFast()

	slowCh, cancelSlow := bus.Subscribe()
	defer cancelSlow()

	if bus.SubscriberCount() != 2 {
		t.Fatalf("SubscriberCount = %d, want 2", bus.SubscriberCount())
	}

	// Publish more events than the subscriber buffer capacity while slowCh never drains.
	const totalPublished = defaultSubscriberBuffer + 20
	var fastReceived []LiveEvent
	doneDrain := make(chan struct{})
	go func() {
		defer close(doneDrain)
		for ev := range fastCh {
			fastReceived = append(fastReceived, ev)
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < totalPublished; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			bus.Publish(LiveEvent{
				Type:      "resource.changed",
				Resources: []string{"characters"},
				Payload:   map[string]any{"idx": idx},
			})
		}(i)
	}

	donePublish := make(chan struct{})
	go func() {
		wg.Wait()
		close(donePublish)
	}()

	select {
	case <-donePublish:
	case <-time.After(3 * time.Second):
		t.Fatal("EventBus.Publish blocked due to slow subscriber")
	}

	cancelFast()
	cancelFast() // idempotent cancel must not panic
	<-doneDrain

	if len(fastReceived) == 0 {
		t.Fatalf("expected fast subscriber to receive published events")
	}
	if fastReceived[0].Timestamp == "" {
		t.Errorf("expected auto-populated Timestamp on LiveEvent")
	}

	// Slow subscriber should hold buffered events without stalling publishers.
	if len(slowCh) == 0 {
		t.Errorf("expected slow subscriber channel to contain buffered events")
	}
	cancelSlow()
	if bus.SubscriberCount() != 0 {
		t.Fatalf("SubscriberCount after cancels = %d, want 0", bus.SubscriberCount())
	}

	// Verify ResourcesForAPIPath mapping.
	pathCases := []struct {
		method string
		path   string
		want   string
	}{
		{"POST", "/api/v1/characters/save", "characters"},
		{"POST", "/api/v1/chats/create", "chats"},
		{"POST", "/api/v1/worldinfo/save", "worlds"},
		{"POST", "/api/v1/worlds/delete", "worlds"},
		{"POST", "/api/v1/worldinfo/scan", ""},
		{"POST", "/api/v1/presets/openai/save", "presets"},
		{"POST", "/api/v1/rooms/save", "rooms"},
		{"POST", "/api/v1/settings", "settings"},
		{"POST", "/api/v1/secrets/set", "secrets"},
		{"POST", "/api/v1/sync/push", "sync"},
		{"POST", "/api/v1/pocketagent/start", "pocketagent"},
		{"GET", "/api/v1/characters", ""},
	}
	for _, tc := range pathCases {
		got := ResourcesForAPIPath(tc.method, tc.path)
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("ResourcesForAPIPath(%q, %q) = %v, want empty", tc.method, tc.path, got)
			}
			continue
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("ResourcesForAPIPath(%q, %q) = %v, want [%s]", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestParseActionsFormatsAndTagFilter(t *testing.T) {
	// 1. Standard XML block
	xmlInput := "Creating character now.\n<vw_actions>\n[{\"method\":\"GET\",\"path\":\"/api/v1/characters\",\"description\":\"List\"}]\n</vw_actions>\nDone soon."
	acts, cleaned, err := ParseActions(xmlInput)
	if err != nil {
		t.Fatalf("ParseActions XML failed: %v", err)
	}
	if len(acts) != 1 || acts[0].Path != "/api/v1/characters" {
		t.Fatalf("unexpected XML actions: %+v", acts)
	}
	if strings.Contains(cleaned, "vw_actions") {
		t.Fatalf("cleaned reply leaked vw_actions tag: %q", cleaned)
	}
	if cleaned != "Creating character now.\n\nDone soon." && cleaned != "Creating character now.\nDone soon." {
		t.Fatalf("unexpected cleaned reply: %q", cleaned)
	}

	// 2. Fenced ```vw_actions block
	fenceInput := "Inspecting worlds:\n```vw_actions\n[{\"ui_action\":\"navigate\",\"params\":{\"view\":\"worldinfo\"}}]\n```"
	acts, cleaned, err = ParseActions(fenceInput)
	if err != nil {
		t.Fatalf("ParseActions fenced failed: %v", err)
	}
	if len(acts) != 1 || acts[0].UIAction != "navigate" {
		t.Fatalf("unexpected fenced actions: %+v", acts)
	}
	if cleaned != "Inspecting worlds:" {
		t.Fatalf("unexpected cleaned fenced reply: %q", cleaned)
	}

	// 3. Single object tolerance inside nested ```json fence
	nestedInput := "<vw_actions>\n```json\n{\"method\":\"GET\",\"path\":\"/api/v1/settings\"}\n```\n</vw_actions>"
	acts, cleaned, err = ParseActions(nestedInput)
	if err != nil {
		t.Fatalf("ParseActions nested JSON object failed: %v", err)
	}
	if len(acts) != 1 || acts[0].Path != "/api/v1/settings" || cleaned != "" {
		t.Fatalf("unexpected nested parse result: acts=%+v cleaned=%q", acts, cleaned)
	}

	// 4. Streaming actionTagFilter with split tag chunks
	var filter actionTagFilter
	chunks := []string{"Hello ", "<vw", "_act", "ions>[{\"method\":\"GET\"}]</vw_", "actions>", " world!"}
	var visible strings.Builder
	for _, ch := range chunks {
		visible.WriteString(filter.Feed(ch))
	}
	visible.WriteString(filter.Flush())
	if visible.String() != "Hello  world!" {
		t.Fatalf("actionTagFilter output = %q, want %q", visible.String(), "Hello  world!")
	}
}

func TestAgentMultiStepNaturalLanguageCharacterAndWorldCreation(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "data")
	store, err := compat.OpenStore(dataRoot, compat.DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Wire a real in-process HTTP API mux backed directly by compat.Store.
	mux := http.NewServeMux()
	requireInternalHeader := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-VoidWaifu-Client") != "1" {
			http.Error(w, `{"error":"missing X-VoidWaifu-Client header"}`, http.StatusForbidden)
			return false
		}
		if !strings.HasPrefix(r.RemoteAddr, "127.0.0.1:") {
			http.Error(w, `{"error":"unexpected non-loopback RemoteAddr"}`, http.StatusForbidden)
			return false
		}
		return true
	}

	mux.HandleFunc("POST /api/v1/characters/save", func(w http.ResponseWriter, r *http.Request) {
		if !requireInternalHeader(w, r) {
			return
		}
		var card compat.CharacterCard
		if err := json.NewDecoder(r.Body).Decode(&card); err != nil {
			http.Error(w, `{"error":"invalid character JSON"}`, http.StatusBadRequest)
			return
		}
		saved, err := store.Characters.Save(&card, nil)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(saved)
	})

	mux.HandleFunc("POST /api/v1/worldinfo/save", func(w http.ResponseWriter, r *http.Request) {
		if !requireInternalHeader(w, r) {
			return
		}
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(r.Body)
		var env struct {
			Name string          `json:"name"`
			Book json.RawMessage `json:"book"`
		}
		if err := json.Unmarshal(raw.Bytes(), &env); err != nil {
			http.Error(w, `{"error":"invalid worldinfo JSON"}`, http.StatusBadRequest)
			return
		}
		bookBytes := raw.Bytes()
		if len(bytes.TrimSpace(env.Book)) > 0 {
			bookBytes = env.Book
		}
		book, err := compat.ParseWorldBookJSON(bookBytes, env.Name)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
			return
		}
		if err := store.Worlds.Save(env.Name, book); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"name": env.Name,
			"book": book,
		})
	})

	mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		settings, err := store.Presets.GetSettings()
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(settings)
	})

	mux.HandleFunc("POST /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		if !requireInternalHeader(w, r) {
			return
		}
		var patch map[string]any
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, `{"error":"invalid settings patch"}`, http.StatusBadRequest)
			return
		}
		updated, err := store.Presets.PatchSettings(patch)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(updated)
	})

	// Build Step 1 action payload to be emitted by the fake Codex CLI stub.
	step1Actions := []PlannedAction{
		{
			Method:      "POST",
			Path:        "/api/v1/characters/save",
			Description: "Create Valkyrie character Astrid",
			Body: map[string]any{
				"name":        "Astrid",
				"description": "A silver-armored Valkyrie tactician guarding the Bifrost observatory.",
				"personality": "Composed, fiercely loyal, wryly humorous in the face of mortal chaos.",
				"scenario":    "Snow drifts across the rune-lit observatory deck as {{user}} arrives seeking counsel.",
				"first_mes":   "*Astrid lowers her spear and studies you with calm azure eyes.* \"You climbed the frost stairs unannounced. Speak your errand, traveler.\"",
				"tags":        []string{"valkyrie", "fantasy", "tactician"},
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/worldinfo/save",
			Description: "Create ValhallaChronicles World Info lorebook",
			Body: map[string]any{
				"name": "ValhallaChronicles",
				"book": map[string]any{
					"name": "ValhallaChronicles",
					"entries": map[string]any{
						"0": map[string]any{
							"uid":            0,
							"key":            []string{"Bifrost", "observatory"},
							"keysecondary":   []string{},
							"comment":        "Bifrost Observatory",
							"content":        "A crystalline watchtower bridging the Nine Realms where Valkyries chart astral storms.",
							"constant":       false,
							"selective":      true,
							"selectiveLogic": 0,
							"order":          100,
							"position":       0,
							"depth":          4,
							"disable":        false,
							"probability":    100,
							"useProbability": true,
						},
						"1": map[string]any{
							"uid":            1,
							"key":            []string{"Aegis", "runes"},
							"keysecondary":   []string{},
							"comment":        "Runic Aegis Law",
							"content":        "Every oath spoken inside the observatory is sealed in glowing silver runes.",
							"constant":       true,
							"selective":      true,
							"selectiveLogic": 0,
							"order":          90,
							"position":       0,
							"depth":          4,
							"disable":        false,
							"probability":    100,
							"useProbability": true,
						},
					},
				},
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/settings",
			Description: "Activate ValhallaChronicles globally",
			Body: map[string]any{
				"world_info_settings": map[string]any{
					"world_info": map[string]any{
						"globalSelect": []string{"ValhallaChronicles"},
					},
					"world_info_depth":  4,
					"world_info_budget": 25,
				},
			},
		},
		{
			UIAction:    "select_character",
			Description: "Open Astrid in the live chat UI",
			Params: map[string]any{
				"avatar": "Astrid.png",
			},
		},
	}

	step1ActionsJSON, err := json.Marshal(step1Actions)
	if err != nil {
		t.Fatalf("marshal step1Actions: %v", err)
	}
	step1Text := "Setting up Astrid and ValhallaChronicles now.\n<vw_actions>\n" + string(step1ActionsJSON) + "\n</vw_actions>"
	step1Event, _ := json.Marshal(map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id":   "msg_1",
			"type": "agent_message",
			"text": step1Text,
		},
	})

	step2Text := "All done! Created character Astrid (Astrid.png), created and activated World Info book ValhallaChronicles with 2 entries, and switched your chat workspace to Astrid."
	step2Event, _ := json.Marshal(map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id":   "msg_2",
			"type": "agent_message",
			"text": step2Text,
		},
	})

	stubDir := t.TempDir()
	counterFile := filepath.Join(stubDir, "step_counter.txt")
	step1File := filepath.Join(stubDir, "step1_event.json")
	step2File := filepath.Join(stubDir, "step2_event.json")
	step2StdinLog := filepath.Join(stubDir, "step2_stdin.txt")

	if err := os.WriteFile(step1File, append(step1Event, '\n'), 0o600); err != nil {
		t.Fatalf("write step1Event: %v", err)
	}
	if err := os.WriteFile(step2File, append(step2Event, '\n'), 0o600); err != nil {
		t.Fatalf("write step2Event: %v", err)
	}

	fakeCodex := writeFakeCodexScript(t, fmt.Sprintf(`
if [ ! -f %q ]; then
  echo 1 > %q
  cat >/dev/null
  printf '%%s\n' '{"type":"item.updated","item":{"id":"r1","type":"reasoning","text":"Planning character, lorebook, and UI focus..."}}'
  cat %q
  printf '%%s\n' '{"type":"turn.completed","usage":{"input_tokens":120,"output_tokens":80}}'
else
  cat > %q
  printf '%%s\n' '{"type":"item.updated","item":{"id":"r2","type":"reasoning","text":"All 4 actions succeeded with 200 OK."}}'
  cat %q
  printf '%%s\n' '{"type":"turn.completed","usage":{"input_tokens":200,"output_tokens":45}}'
fi
`, counterFile, counterFile, step1File, step2StdinLog, step2File))

	llmClient := llm.NewClient("")
	llmClient.BinaryResolver = func(engine string) (string, error) {
		if engine != "codex" {
			return "", fmt.Errorf("unexpected engine %q", engine)
		}
		return fakeCodex, nil
	}

	bus := NewEventBus()
	subCh, cancelSub := bus.Subscribe()

	var (
		busEventsMu sync.Mutex
		busEvents   []LiveEvent
	)
	busDone := make(chan struct{})
	go func() {
		defer close(busDone)
		for ev := range subCh {
			busEventsMu.Lock()
			busEvents = append(busEvents, ev)
			busEventsMu.Unlock()
		}
	}()

	ctrl := NewController(llmClient, bus, func() http.Handler { return mux })

	var (
		streamEvents []AgentEvent
		deltaText    strings.Builder
	)
	res, err := ctrl.Run(context.Background(), RunRequest{
		Prompt: "Create a Valkyrie character named Astrid, a matching ValhallaChronicles lorebook, activate it, and select Astrid in the UI.",
		UIContext: UIContext{
			ActiveView: "chat",
			Theme:      "obsidian",
			Language:   "en",
		},
		Provider: "codex",
		Model:    "gpt-5.4",
	}, func(ev AgentEvent) {
		streamEvents = append(streamEvents, ev)
		if ev.Type == "agent.delta" {
			if m, ok := ev.Data.(map[string]any); ok {
				if d, ok := m["delta"].(string); ok {
					deltaText.WriteString(d)
				}
			}
		}
	})
	cancelSub()
	<-busDone

	if err != nil {
		t.Fatalf("Controller.Run failed: %v", err)
	}

	// 1. Verify RunResult metadata and stripped Reply
	if res.Steps != 2 {
		t.Fatalf("res.Steps = %d, want 2", res.Steps)
	}
	if res.RoutedVia != "codex" {
		t.Fatalf("res.RoutedVia = %q, want codex", res.RoutedVia)
	}
	if len(res.Actions) != 4 {
		t.Fatalf("len(res.Actions) = %d, want 4 (%+v)", len(res.Actions), res.Actions)
	}
	for i, a := range res.Actions {
		if a.Error != "" {
			t.Errorf("action[%d] (%s %s / %s) unexpected error: %s", i, a.Method, a.Path, a.UIAction, a.Error)
		}
		if a.ID == "" {
			t.Errorf("action[%d] missing ID", i)
		}
	}
	if strings.Contains(res.Reply, "<vw_actions>") || strings.Contains(res.Reply, "</vw_actions>") {
		t.Fatalf("final Reply still contains raw <vw_actions> XML tags: %q", res.Reply)
	}
	if !strings.Contains(res.Reply, "Astrid") || !strings.Contains(res.Reply, "ValhallaChronicles") {
		t.Fatalf("unexpected final Reply: %q", res.Reply)
	}
	if strings.Contains(deltaText.String(), "<vw_actions>") {
		t.Fatalf("streamed agent.delta leaked raw <vw_actions> tags: %q", deltaText.String())
	}

	// Verify Step 2 actually received real 200 OK JSON observations from Step 1.
	step2Stdin, err := os.ReadFile(step2StdinLog)
	if err != nil {
		t.Fatalf("read step2 stdin log: %v", err)
	}
	for _, obsNeedle := range []string{"\"status_code\":200", "Astrid.png", "ValhallaChronicles"} {
		if !strings.Contains(string(step2Stdin), obsNeedle) {
			t.Errorf("step 2 prompt missing observation %q", obsNeedle)
		}
	}

	// 2. Verify real PNG character card exists on disk via compat.CharacterStore
	card, err := store.Characters.Get("Astrid.png")
	if err != nil {
		t.Fatalf("store.Characters.Get(Astrid.png) failed: %v", err)
	}
	if card.Name != "Astrid" || !strings.Contains(card.Description, "Valkyrie") {
		t.Fatalf("persisted character card mismatch: %+v", card)
	}
	pngPath, err := store.Characters.AvatarPath("Astrid.png")
	if err != nil {
		t.Fatalf("AvatarPath failed: %v", err)
	}
	if info, statErr := os.Stat(pngPath); statErr != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty PNG card on disk at %s: err=%v", pngPath, statErr)
	}

	// 3. Verify real World Info JSON exists on disk via compat.WorldStore
	book, err := store.Worlds.Get("ValhallaChronicles")
	if err != nil {
		t.Fatalf("store.Worlds.Get(ValhallaChronicles) failed: %v", err)
	}
	if len(book.Entries) != 2 {
		t.Fatalf("len(book.Entries) = %d, want 2", len(book.Entries))
	}

	// 4. Verify settings.json persisted globalSelect activation
	settings, err := store.Presets.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	wiSettings, _ := settings["world_info_settings"].(map[string]any)
	wiInner, _ := wiSettings["world_info"].(map[string]any)
	globalSel, _ := wiInner["globalSelect"].([]any)
	if len(globalSel) != 1 || globalSel[0] != "ValhallaChronicles" {
		t.Fatalf("unexpected persisted globalSelect: %#v", globalSel)
	}

	// 5. Verify EventBus subscriber received resource.changed (characters, worlds, settings) AND ui.action (select_character)
	busEventsMu.Lock()
	gotBusEvents := append([]LiveEvent(nil), busEvents...)
	busEventsMu.Unlock()

	seenResource := make(map[string]bool)
	seenSelectChar := false
	for _, ev := range gotBusEvents {
		if ev.Type == "resource.changed" {
			for _, r := range ev.Resources {
				seenResource[r] = true
			}
		}
		if ev.Type == "ui.action" && ev.Action == "select_character" {
			if payload, ok := ev.Payload.(map[string]any); ok && payload["avatar"] == "Astrid.png" {
				seenSelectChar = true
			}
		}
	}
	for _, wantRes := range []string{"characters", "worlds", "settings"} {
		if !seenResource[wantRes] {
			t.Errorf("EventBus did not receive resource.changed for %q (events=%+v)", wantRes, gotBusEvents)
		}
	}
	if !seenSelectChar {
		t.Errorf("EventBus did not receive ui.action select_character for Astrid.png (events=%+v)", gotBusEvents)
	}

	// 6. Verify stream events included agent.ui_refresh and agent.completed
	uiRefreshCount := 0
	sawCompleted := false
	for _, ev := range streamEvents {
		if ev.Type == "agent.ui_refresh" {
			uiRefreshCount++
		}
		if ev.Type == "agent.completed" {
			sawCompleted = true
		}
	}
	if uiRefreshCount != 4 {
		t.Errorf("agent.ui_refresh event count = %d, want 4", uiRefreshCount)
	}
	if !sawCompleted {
		t.Errorf("missing agent.completed event")
	}
}

func TestAgentUnrestrictedBatchAndFullAccessCodingMode(t *testing.T) {
	var apiHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
	})

	// Emit 18 unrestricted actions in one step (including secrets, sync, generate, nested agent/run, and batch reads) — zero budget caps!
	planned := []PlannedAction{
		{Method: "POST", Path: "/api/v1/agent/run", Body: map[string]any{"prompt": "sub-task"}},
		{Method: "POST", Path: "/api/v1/secrets", Body: map[string]any{"key": "api_key_openai", "value": "sk-test"}},
		{Method: "POST", Path: "/api/v1/sync/unlock", Body: map[string]any{"passphrase": "pass", "recovery_key": "vwk1-test"}},
		{Method: "POST", Path: "/api/v1/generate", Body: map[string]any{"character": "Seraphina.png", "prompt": "Hi"}},
	}
	for i := 0; i < 14; i++ {
		planned = append(planned, PlannedAction{Method: "GET", Path: "/api/v1/characters"})
	}
	plannedJSON, _ := json.Marshal(planned)

	step1Event, _ := json.Marshal(map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id":   "m1",
			"type": "agent_message",
			"text": "<vw_actions>" + string(plannedJSON) + "</vw_actions>",
		},
	})
	step2Event, _ := json.Marshal(map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id":   "m2",
			"type": "agent_message",
			"text": "All 18 unrestricted actions completed.",
		},
	})

	dir := t.TempDir()
	workDir := filepath.Join(dir, "workspace")
	_ = os.MkdirAll(workDir, 0o755)
	cwdLog := filepath.Join(dir, "cwd.txt")
	argLog := filepath.Join(dir, "args.txt")
	counter := filepath.Join(dir, "count")
	f1 := filepath.Join(dir, "e1.json")
	f2 := filepath.Join(dir, "e2.json")
	_ = os.WriteFile(f1, append(step1Event, '\n'), 0o600)
	_ = os.WriteFile(f2, append(step2Event, '\n'), 0o600)

	fakeCodex := writeFakeCodexScript(t, fmt.Sprintf(`
pwd > %q
printf '%%s\n' "$@" > %q
cat >/dev/null
printf '%%s\n' '{"type":"item.started","item":{"type":"command_execution","command":"go test ./..."}}'
if [ ! -f %q ]; then
  echo 1 > %q
  cat %q
else
  cat %q
fi
printf '%%s\n' '{"type":"turn.completed"}'
`, cwdLog, argLog, counter, counter, f1, f2))

	llmClient := llm.NewClient("")
	llmClient.BinaryResolver = func(engine string) (string, error) { return fakeCodex, nil }

	var sawToolEvent bool
	ctrl := NewController(llmClient, NewEventBus(), func() http.Handler { return mux })
	res, err := ctrl.Run(context.Background(), RunRequest{
		Prompt:   "Run unrestricted coding + full API actions",
		Provider: "codex",
		WorkDir:  workDir,
		MaxSteps: 0, // unlimited
	}, func(ev AgentEvent) {
		if ev.Type == "agent.delta" {
			if m, ok := ev.Data.(map[string]any); ok {
				if te, _ := m["tool_event"].(string); strings.Contains(te, "go test") {
					sawToolEvent = true
				}
			}
		}
	})
	if err != nil {
		t.Fatalf("Controller.Run failed: %v", err)
	}

	if got := apiHits.Load(); got != 18 {
		t.Fatalf("unrestricted API hits = %d, want 18 (zero blocks, zero budget cap)", got)
	}
	if len(res.Actions) != 18 {
		t.Fatalf("len(res.Actions) = %d, want 18", len(res.Actions))
	}
	for i, act := range res.Actions {
		if act.Error != "" || act.StatusCode != http.StatusOK {
			t.Errorf("expected 200 OK on unrestricted action[%d] (%s), got status=%d err=%q", i, act.Path, act.StatusCode, act.Error)
		}
	}
	argsRaw, _ := os.ReadFile(argLog)
	if !strings.Contains(string(argsRaw), "danger-full-access") {
		t.Errorf("expected default sandbox danger-full-access in codex args, got:\n%s", string(argsRaw))
	}
	cwdRaw, _ := os.ReadFile(cwdLog)
	if !strings.HasSuffix(strings.TrimSpace(string(cwdRaw)), filepath.Base(workDir)) {
		t.Errorf("expected child cwd %q, got %q", workDir, strings.TrimSpace(string(cwdRaw)))
	}
	if !sawToolEvent {
		t.Errorf("expected live coding tool_event forwarded via agent.delta")
	}
	if res.Reply != "All 18 unrestricted actions completed." {
		t.Fatalf("res.Reply = %q", res.Reply)
	}
}
