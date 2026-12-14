package compat

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func chdirRepoRoot(t *testing.T) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(orig, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "default", "content", "default_Seraphina.png")); err == nil {
		if err := os.Chdir(root); err != nil {
			t.Fatalf("chdir repo root: %v", err)
		}
		t.Cleanup(func() { _ = os.Chdir(orig) })
	}
}

func TestOpenStoreAndDefaultSeeding(t *testing.T) {
	chdirRepoRoot(t)
	tmp := t.TempDir()

	store, err := OpenStore(tmp, "")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	if store.Dirs.Handle != DefaultUserHandle {
		t.Fatalf("expected handle %q, got %q", DefaultUserHandle, store.Dirs.Handle)
	}

	// Verify seeded presets across all 6 directories.
	openaiPresets, err := store.Presets.ListOpenAI()
	if err != nil || len(openaiPresets) == 0 {
		t.Fatalf("expected seeded openai presets, got %v (err=%v)", openaiPresets, err)
	}
	for _, cat := range []string{"textgen", "instruct", "context", "sysprompt", "reasoning"} {
		list, err := store.Presets.ListCategory(cat)
		if err != nil || len(list) == 0 {
			t.Fatalf("expected seeded %s presets, got %v (err=%v)", cat, list, err)
		}
	}

	// Verify seeded Seraphina.png and Eldoria.json.
	seraphina, err := store.Characters.Get("Seraphina.png")
	if err != nil {
		t.Fatalf("expected seeded Seraphina.png: %v", err)
	}
	if seraphina.Name != "Seraphina" {
		t.Fatalf("expected character name Seraphina, got %q", seraphina.Name)
	}

	worlds, err := store.Worlds.List()
	if err != nil || len(worlds) == 0 || worlds[0] != "Eldoria" {
		t.Fatalf("expected seeded Eldoria world, got %v (err=%v)", worlds, err)
	}
}

func TestCharacterStoreLifecycleAndThumbnails(t *testing.T) {
	chdirRepoRoot(t)
	store, err := OpenStore(t.TempDir(), "tester")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Cold List then warm List (L1 cache hit).
	cards, err := store.Characters.List()
	if err != nil || len(cards) != 1 {
		t.Fatalf("expected 1 seeded card, got %d (err=%v)", len(cards), err)
	}
	start := time.Now()
	cards2, err := store.Characters.List()
	elapsed := time.Since(start)
	if err != nil || len(cards2) != 1 {
		t.Fatalf("warm list failed: %d (err=%v)", len(cards2), err)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("warm cached List took too long: %v", elapsed)
	}

	// Get by stem and case-insensitive name.
	if _, err := store.Characters.Get("Seraphina"); err != nil {
		t.Fatalf("Get by stem failed: %v", err)
	}
	if _, err := store.Characters.Get("seraphina"); err != nil {
		t.Fatalf("Get by case-insensitive name failed: %v", err)
	}
	if _, err := store.Characters.Get("../etc/passwd"); err == nil {
		t.Fatalf("expected traversal Get to fail")
	}
	if _, err := store.Characters.AvatarPath("../../escape.png"); err == nil {
		t.Fatalf("expected traversal AvatarPath to fail")
	}

	// Save brand new card without PNG (placeholder generation) + CharacterBook + unknown Raw field.
	newCard := &CharacterCard{
		Name:               "Astra",
		Description:        "Starlight navigator",
		Personality:        "Calm and curious",
		Scenario:           "Orbital observatory",
		FirstMes:           "Welcome aboard.",
		AlternateGreetings: []string{"Systems online."},
		Tags:               []string{"sci-fi"},
		PostHistoryInstr:   "Stay in character.",
		CharacterBook: &WorldInfoBook{
			Name: "Astra Lore",
			Entries: []*WorldInfoEntry{
				{UID: 1, Key: []string{"nebula"}, Content: "The nebula glows violet.", Order: 50, Position: WorldPositionAfterChar},
			},
		},
		Raw: map[string]any{
			"custom_top_field": "preserve_me",
			"data": map[string]any{
				"custom_data_field": 42,
			},
		},
	}
	saved, err := store.Characters.Save(newCard, nil)
	if err != nil {
		t.Fatalf("Save new card: %v", err)
	}
	if saved.Avatar != "Astra.png" || saved.Spec != "chara_card_v2" || saved.SpecVersion != "2.0" {
		t.Fatalf("unexpected saved metadata: avatar=%q spec=%q ver=%q", saved.Avatar, saved.Spec, saved.SpecVersion)
	}
	if saved.CharacterBook == nil || len(saved.CharacterBook.Entries) != 1 {
		t.Fatalf("expected CharacterBook round-trip, got %+v", saved.CharacterBook)
	}
	if saved.Raw["custom_top_field"] != "preserve_me" {
		t.Fatalf("lost custom_top_field in Raw: %+v", saved.Raw)
	}

	// Update existing card without providing PNG -> splices into existing PNG and preserves Raw.
	saved.Description = "Updated navigator"
	updated, err := store.Characters.Save(saved, nil)
	if err != nil {
		t.Fatalf("Save update: %v", err)
	}
	if updated.Description != "Updated navigator" || updated.Raw["custom_top_field"] != "preserve_me" {
		t.Fatalf("update did not preserve fields: %+v", updated)
	}

	// ImportPNG: duplicate PNG avoids collision, JSON import generates placeholder PNG, garbage rejected.
	seraphinaBytes, err := os.ReadFile(filepath.Join(store.Dirs.Characters, "Seraphina.png"))
	if err != nil {
		t.Fatalf("read Seraphina.png: %v", err)
	}
	imp1, err := store.Characters.ImportPNG("Seraphina.png", seraphinaBytes)
	if err != nil {
		t.Fatalf("ImportPNG duplicate: %v", err)
	}
	if imp1.Avatar == "Seraphina.png" {
		t.Fatalf("expected collision avoidance, got %q", imp1.Avatar)
	}

	jsonCard := []byte(`{"spec":"chara_card_v2","spec_version":"2.0","data":{"name":"JsonHero","description":"From JSON","first_mes":"Hi!"}}`)
	impJSON, err := store.Characters.ImportPNG("JsonHero.json", jsonCard)
	if err != nil {
		t.Fatalf("ImportPNG JSON: %v", err)
	}
	if impJSON.Name != "JsonHero" || impJSON.Avatar != "JsonHero.png" {
		t.Fatalf("unexpected JSON import result: %+v", impJSON)
	}

	if _, err := store.Characters.ImportPNG("bad.png", []byte("not a png")); err == nil {
		t.Fatalf("expected invalid PNG signature error")
	}
	if _, err := store.Characters.ImportPNG("huge.png", make([]byte, maxImportCardBytes+1)); err == nil {
		t.Fatalf("expected max size rejection")
	}

	// Concurrent ThumbnailPath generation & CatmullRom bounds check.
	var wg sync.WaitGroup
	thumbPaths := make([]string, 12)
	thumbErrs := make([]error, 12)
	for i := range thumbPaths {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			thumbPaths[idx], thumbErrs[idx] = store.Characters.ThumbnailPath("Seraphina.png")
		}(i)
	}
	wg.Wait()
	for i := range thumbPaths {
		if thumbErrs[i] != nil {
			t.Fatalf("ThumbnailPath[%d] error: %v", i, thumbErrs[i])
		}
	}
	tf, err := os.Open(thumbPaths[0])
	if err != nil {
		t.Fatalf("open thumbnail: %v", err)
	}
	cfg, err := png.DecodeConfig(tf)
	_ = tf.Close()
	if err != nil {
		t.Fatalf("decode thumbnail PNG: %v", err)
	}
	if cfg.Width > maxThumbWidth || cfg.Height > maxThumbHeight || cfg.Width == 0 || cfg.Height == 0 {
		t.Fatalf("unexpected thumbnail dimensions: %dx%d", cfg.Width, cfg.Height)
	}

	// Create chat then Delete character with deleteChats=true.
	if _, err := store.Chats.CreateChat("Astra.png", "User", "Astra", "Hello", nil); err != nil {
		t.Fatalf("CreateChat for Astra: %v", err)
	}
	chatDir, _ := store.Chats.ChatDirForCharacter("Astra.png")
	if err := store.Characters.Delete("Astra.png", true); err != nil {
		t.Fatalf("Delete Astra: %v", err)
	}
	if _, err := os.Stat(chatDir); !os.IsNotExist(err) {
		t.Fatalf("expected chat dir deleted, stat err=%v", err)
	}
}

func TestChatStoreLifecycleIntegrityConcurrencyAndSearch(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "chat-tester")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	if _, err := store.Chats.ChatDirForCharacter("../bad"); err == nil {
		t.Fatalf("expected traversal rejection")
	}

	created, err := store.Chats.CreateChat("Seraphina.png", "Neo", "Seraphina", "Welcome to Eldoria!", []string{"Greetings, traveler."})
	if err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	if len(created.Messages) != 1 || len(created.Messages[0].Swipes) != 2 {
		t.Fatalf("expected greeting with 2 swipes, got %+v", created.Messages)
	}

	// O(1) Append with matching integrity token.
	size1, hash1, err := store.Chats.AppendMessages("Seraphina.png", created.FileName, created.FileSize, created.TailHash, []ChatMessage{
		{Name: "Neo", IsUser: true, SendDate: time.Now().UTC().Format(time.RFC3339), Mes: "Tell me about the Shadowfangs."},
	})
	if err != nil {
		t.Fatalf("AppendMessages valid: %v", err)
	}
	if size1 <= created.FileSize || hash1 == created.TailHash {
		t.Fatalf("expected updated size and tail hash")
	}

	// Stale integrity token must return ErrIntegrityMismatch.
	if _, _, err := store.Chats.AppendMessages("Seraphina.png", created.FileName, created.FileSize, created.TailHash, []ChatMessage{
		{Name: "Neo", IsUser: true, Mes: "stale"},
	}); !errors.Is(err, ErrIntegrityMismatch) {
		t.Fatalf("expected ErrIntegrityMismatch, got %v", err)
	}

	// Concurrent unchecked appends must serialize safely without corrupting JSONL.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, appendErr := store.Chats.AppendMessages("Seraphina.png", created.FileName, -1, "", []ChatMessage{
				{Name: "Neo", IsUser: true, Mes: "concurrent message"},
			})
			if appendErr != nil {
				t.Errorf("concurrent append %d failed: %v", idx, appendErr)
			}
		}(i)
	}
	wg.Wait()

	// Huge message line (>256KB) round-trip via GetChat.
	hugeText := strings.Repeat("A", 300*1024) + " needle_token_xyz"
	if _, _, err := store.Chats.AppendMessages("Seraphina.png", created.FileName, -1, "", []ChatMessage{
		{Name: "Seraphina", IsUser: false, Mes: hugeText},
	}); err != nil {
		t.Fatalf("append huge message: %v", err)
	}

	loaded, err := store.Chats.GetChat("Seraphina.png", created.FileName)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if len(loaded.Messages) != 13 {
		t.Fatalf("expected 13 messages, got %d", len(loaded.Messages))
	}

	// ListChats.
	infos, err := store.Chats.ListChats("Seraphina.png")
	if err != nil || len(infos) != 1 || infos[0].MessageCount != 13 {
		t.Fatalf("unexpected ListChats: %+v (err=%v)", infos, err)
	}

	// Throttled backup check: second immediate SaveChat should not create a second backup.
	if _, _, err := store.Chats.SaveChat("Seraphina.png", created.FileName, loaded.Header, loaded.Messages); err != nil {
		t.Fatalf("SaveChat: %v", err)
	}
	backups1, _ := os.ReadDir(store.Dirs.Backups)
	if len(backups1) != 1 {
		t.Fatalf("expected 1 throttled backup, got %d", len(backups1))
	}

	// SearchChats across all characters.
	hits, err := store.Chats.SearchChats("", "NEEDLE_TOKEN_XYZ", 10)
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Snippet, "needle_token_xyz") {
		t.Fatalf("unexpected SearchChats hits: %+v (err=%v)", hits, err)
	}

	// RenameChat and DeleteChat.
	renamed, err := store.Chats.RenameChat("Seraphina.png", created.FileName, "Renamed Chat")
	if err != nil || renamed != "Renamed Chat.jsonl" {
		t.Fatalf("RenameChat failed: %q (err=%v)", renamed, err)
	}
	if err := store.Chats.DeleteChat("Seraphina.png", renamed); err != nil {
		t.Fatalf("DeleteChat failed: %v", err)
	}
}

func TestWorldInfoParseAndScan(t *testing.T) {
	chdirRepoRoot(t)
	store, err := OpenStore(t.TempDir(), "wi-tester")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Real SillyTavern Eldoria.json map format.
	eldoria, err := store.Worlds.Get("Eldoria")
	if err != nil {
		t.Fatalf("Get Eldoria: %v", err)
	}
	if len(eldoria.Entries) == 0 {
		t.Fatalf("expected Eldoria entries")
	}
	matches := ScanWorldInfo([]*WorldInfoBook{eldoria}, []string{"What are the Shadowfangs in Eldoria?"}, WorldScanOptions{ScanDepth: 4})
	if len(matches) < 2 {
		t.Fatalf("expected at least 2 matches in Eldoria, got %d", len(matches))
	}

	// V2/V3 character_book array format with string uid/position, null fields, enabled=false, regex, selective logic, token budget.
	v2Raw := []byte(`{
		"name": "TestBook",
		"entries": [
			{"id": "10", "keys": ["alpha"], "content": "Disabled entry", "enabled": false, "insertion_order": 500, "position": "before_char"},
			{"id": "11", "keys": [], "content": "Always included constant", "constant": true, "enabled": true, "insertion_order": 300, "position": "before_char", "role": null, "caseSensitive": null, "matchWholeWords": null, "scanDepth": null},
			{"id": "12", "keys": ["/dragon\\s+\\d+/i"], "content": "Regex matched dragon lore", "enabled": true, "insertion_order": 200, "position": "after_char"},
			{"id": "13", "keys": ["sword"], "secondary_keys": ["fire", "ice"], "selective": true, "selectiveLogic": 3, "content": "Elemental blade lore", "enabled": true, "insertion_order": 150, "position": "4"},
			{"id": "14", "keys": ["wood"], "content": "Whole word wood lore", "enabled": true, "insertion_order": 120, "matchWholeWords": true},
			{"id": "15", "keys": ["never"], "content": "Zero probability", "enabled": true, "useProbability": true, "probability": 0, "insertion_order": 400}
		]
	}`)
	book, err := ParseWorldBookJSON(v2Raw, "Fallback")
	if err != nil {
		t.Fatalf("ParseWorldBookJSON V2: %v", err)
	}
	if len(book.Entries) != 6 || book.Entries[3].Position != 4 || book.Entries[0].Disable != true {
		t.Fatalf("unexpected parsed V2 book: %+v", book.Entries)
	}

	scan := ScanWorldInfo(
		[]*WorldInfoBook{book},
		[]string{"The DRAGON 99 breathed fire and ice onto the sword inside the woods, never failing."},
		WorldScanOptions{ScanDepth: 4, TokenBudget: 15},
	)
	// Constant (order 300, ~6 tokens) + Regex (order 200, ~6 tokens) = 12 tokens;
	// Elemental blade (order 150, ~5 tokens) exceeds budget 15; whole-word "wood" does not match "woods";
	// disabled & prob=0 skipped.
	if len(scan) != 2 || scan[0].Entry.UID != 11 || scan[1].Entry.UID != 12 {
		t.Fatalf("unexpected scan result with token budget: %+v", scan)
	}

	// Save & reload round-trip.
	if err := store.Worlds.Save("CustomLore", book); err != nil {
		t.Fatalf("WorldStore.Save: %v", err)
	}
	reloaded, err := store.Worlds.Get("CustomLore")
	if err != nil || len(reloaded.Entries) != 6 {
		t.Fatalf("WorldStore reload failed: %v", err)
	}
	if err := store.Worlds.Delete("CustomLore"); err != nil {
		t.Fatalf("WorldStore.Delete: %v", err)
	}
}

func TestPresetStoreAndSettings(t *testing.T) {
	chdirRepoRoot(t)
	store, err := OpenStore(t.TempDir(), "preset-tester")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	preset, err := store.Presets.GetOpenAI("Default")
	if err != nil {
		t.Fatalf("GetOpenAI Default: %v", err)
	}
	if preset.Raw["minimax_model"] == nil {
		t.Fatalf("expected unknown SillyTavern field minimax_model preserved in Raw")
	}

	preset.Temperature = 0.77
	if err := store.Presets.SaveOpenAI("Default", preset); err != nil {
		t.Fatalf("SaveOpenAI: %v", err)
	}

	reloaded, err := store.Presets.GetOpenAI("Default")
	if err != nil {
		t.Fatalf("reload Default: %v", err)
	}
	if reloaded.Temperature != 0.77 || reloaded.Raw["minimax_model"] == nil {
		t.Fatalf("lossless SaveOpenAI failed: temp=%v raw_minimax=%v", reloaded.Temperature, reloaded.Raw["minimax_model"])
	}

	// Strict category allow-list.
	if _, err := store.Presets.ListCategory("invalid_cat"); err == nil {
		t.Fatalf("expected disallowed category error")
	}
	if err := store.Presets.SaveCategoryRaw("sysprompt", "CustomSys", map[string]any{"name": "CustomSys", "content": "Be brief."}); err != nil {
		t.Fatalf("SaveCategoryRaw: %v", err)
	}
	catData, err := store.Presets.GetCategoryRaw("sysprompt", "CustomSys")
	if err != nil || catData["content"] != "Be brief." {
		t.Fatalf("GetCategoryRaw failed: %+v (err=%v)", catData, err)
	}

	// Settings deep merge.
	merged, err := store.Presets.PatchSettings(map[string]any{
		"name1": "Neo",
		"world_info_settings": map[string]any{
			"world_info_depth": 8,
		},
	})
	if err != nil {
		t.Fatalf("PatchSettings: %v", err)
	}
	if merged["name1"] != "Neo" {
		t.Fatalf("expected patched name1=Neo, got %v", merged["name1"])
	}
	wiSettings, _ := merged["world_info_settings"].(map[string]any)
	if wiSettings == nil || wiSettings["world_info_budget"] == nil {
		t.Fatalf("deep merge clobbered sibling key world_info_budget: %+v", wiSettings)
	}
}

func TestSecretStoreFormatsPermissionsAndMasking(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "secret-tester")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Legacy flat string format.
	legacyJSON := []byte(`{"api_key_openai": "sk-legacy1234567890"}`)
	if err := WriteFileAtomic(store.Dirs.SecretsFile, legacyJSON, 0o600); err != nil {
		t.Fatalf("write legacy secrets: %v", err)
	}
	if got := store.Secrets.GetActive("api_key_openai"); got != "sk-legacy1234567890" {
		t.Fatalf("expected legacy secret, got %q", got)
	}

	// Set multi-key & verify 0600 permissions.
	if err := store.Secrets.Set("api_key_openai", "sk-proj-newkey9876", "Work"); err != nil {
		t.Fatalf("Set secret: %v", err)
	}
	if got := store.Secrets.GetActive("api_key_openai"); got != "sk-proj-newkey9876" {
		t.Fatalf("expected updated active secret, got %q", got)
	}
	info, err := os.Stat(store.Dirs.SecretsFile)
	if err != nil {
		t.Fatalf("stat secrets.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on secrets.json, got %o", perm)
	}

	// Env fallback.
	t.Setenv("DEEPSEEK_API_KEY", "sk-deepseek-env5555")
	if got := store.Secrets.GetActive("api_key_deepseek"); got != "sk-deepseek-env5555" {
		t.Fatalf("expected DEEPSEEK_API_KEY fallback, got %q", got)
	}

	// ListSummaries must mask and never leak plaintext.
	summaries, err := store.Secrets.ListSummaries()
	if err != nil || len(summaries) < 2 {
		t.Fatalf("unexpected ListSummaries: %+v (err=%v)", summaries, err)
	}
	rawSummaryJSON, _ := json.Marshal(summaries)
	if bytes.Contains(rawSummaryJSON, []byte("newkey9876")) || bytes.Contains(rawSummaryJSON, []byte("deepseek-env")) {
		t.Fatalf("plaintext secret leaked in ListSummaries: %s", rawSummaryJSON)
	}

	if MaskSecret("sk-proj-abcdef1234") != "sk-...1234" {
		t.Fatalf("unexpected mask: %q", MaskSecret("sk-proj-abcdef1234"))
	}
	if MaskSecret("short") != "****" {
		t.Fatalf("unexpected short mask: %q", MaskSecret("short"))
	}

	if err := store.Secrets.Delete("api_key_openai"); err != nil {
		t.Fatalf("Delete secret: %v", err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if got := store.Secrets.GetActive("api_key_openai"); got != "" {
		t.Fatalf("expected empty secret after delete, got %q", got)
	}
}
