package compat

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScanAndImportSillyTavernData(t *testing.T) {
	tmp := t.TempDir()
	fakeST := filepath.Join(tmp, "SillyTavern")
	stUser := filepath.Join(fakeST, "data", DefaultUserHandle)

	// Build a realistic SillyTavern user directory
	for _, sub := range []string{"extensions/third-party/demo/assets", "characters", "chats/Aria", "worlds", "OpenAI Settings", "groups", "group chats"} {
		if err := os.MkdirAll(filepath.Join(stUser, sub), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", sub, err)
		}
	}
	// Seed valid PNG card via CharacterStore on fakeST
	stStore, err := OpenStore(filepath.Join(fakeST, "data"), DefaultUserHandle)
	if err != nil {
		t.Fatalf("OpenStore fakeST: %v", err)
	}
	if _, err := stStore.Characters.Save(&CharacterCard{Name: "Aria", Description: "Migrated card", FirstMes: "Hi from ST!"}, nil); err != nil {
		t.Fatalf("save Aria: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "chats", "Aria", "session1.jsonl"), []byte(`{"user_name":"Neo","character_name":"Aria"}`+"\n"+`{"name":"Aria","is_user":false,"mes":"Hi from ST!"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write chat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "worlds", "MyLore.json"), []byte(`{"name":"MyLore","entries":{}}`), 0o644); err != nil {
		t.Fatalf("write world: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "OpenAI Settings", "MyPreset.json"), []byte(`{"temperature":0.9,"prompts":[]}`), 0o644); err != nil {
		t.Fatalf("write preset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "groups", "party.json"), []byte(`{"id":"party","name":"Party","members":["Aria.png"]}`), 0o644); err != nil {
		t.Fatalf("write group: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "settings.json"), []byte(`{"name1":"OldNeo","language":"zh-cn"}`), 0o644); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stUser, "secrets.json"), []byte(`{"api_key_openai":[{"id":"1","value":"sk-st-secret","active":true}]}`), 0o600); err != nil {
		t.Fatalf("write secrets: %v", err)
	}

	files := map[string]string{"manifest.json": `{"display_name":"Demo"}`, "index.js": "export default 1", "assets/style.css": "body {}"}
	ext := filepath.Join(stUser, "extensions/third-party/demo")
	for file, data := range files {
		if err := os.WriteFile(filepath.Join(ext, file), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(stUser, "secrets.json"), filepath.Join(ext, "escape")); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(fakeST, "public", "scripts", "extensions", "third-party")
	for _, name := range []string{"demo", "shared"} {
		dir := filepath.Join(global, name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"display_name":"Shared"}`), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(global, ".gitkeep"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	vwData := filepath.Join(tmp, "voidwaifu-data")
	if _, err := OpenStore(vwData, DefaultUserHandle); err != nil {
		t.Fatalf("OpenStore vwData: %v", err)
	}

	if !ShouldPromptMigration(vwData, DefaultUserHandle) {
		t.Fatalf("expected fresh VoidWaifu install to prompt migration")
	}

	cands := ScanSillyTavernDirs(vwData, fakeST)
	found := false
	for _, c := range cands {
		if canonicalPath(c.RootPath) == canonicalPath(stUser) {
			found = true
			if c.Extensions != 2 || c.Characters < 1 || c.Chats != 1 || c.Worlds < 1 || c.Presets < 1 || c.Groups != 1 || !c.HasSettings || !c.HasSecrets {
				t.Fatalf("unexpected candidate stats: %+v", c)
			}
		}
	}
	if !found {
		t.Fatalf("expected fake SillyTavern %s in scan results: %+v", stUser, cands)
	}

	// Execute safe non-destructive import
	res, err := ImportSillyTavernData(fakeST, vwData, DefaultUserHandle, ImportOptions{
		IncludeSecrets: true,
		Overwrite:      false,
	})
	if err != nil {
		t.Fatalf("ImportSillyTavernData: %v", err)
	}
	if res.Extensions != 2 || res.Characters < 1 || res.Chats != 1 || res.Worlds < 1 || res.Presets < 1 || res.Groups != 1 || !res.Settings || !res.Secrets {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// Verify imported data is immediately usable by VoidWaifu Store and secrets.json is 0600
	vwStore, err := OpenStore(vwData, DefaultUserHandle)
	if err != nil {
		t.Fatalf("reopen vwStore: %v", err)
	}
	aria, err := vwStore.Characters.Get("Aria.png")
	if err != nil || aria.Description != "Migrated card" {
		t.Fatalf("Aria card not imported cleanly: err=%v card=%+v", err, aria)
	}
	if _, err := vwStore.Worlds.Get("MyLore"); err != nil {
		t.Fatalf("MyLore world not imported: %v", err)
	}
	if fi, err := os.Stat(vwStore.Dirs.SecretsFile); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("imported secrets.json permissions unsafe: err=%v mode=%o", err, fi.Mode().Perm())
	}

	if _, err := os.Stat(filepath.Join(vwStore.Dirs.Extensions, "shared", "manifest.json")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(vwStore.Dirs.Extensions, "demo")
	for _, root := range []string{ext, dst} {
		for file, data := range files {
			b, err := os.ReadFile(filepath.Join(root, file))
			if err != nil || string(b) != data {
				t.Fatalf("%s/%s: %q %v", root, file, b, err)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(dst, "escape")); !os.IsNotExist(err) {
		t.Fatal("copied escaping link")
	}
	t.Run("overwrite nested and global extensions", func(t *testing.T) {
		for _, src := range []string{ext, filepath.Join(global, "shared")} {
			if err := os.WriteFile(filepath.Join(src, "manifest.json"), []byte(`{"version":"2"}`), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ImportSillyTavernData(fakeST, vwData, DefaultUserHandle, ImportOptions{Overwrite: true}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"demo", "shared"} {
			b, err := os.ReadFile(filepath.Join(vwStore.Dirs.Extensions, name, "manifest.json"))
			if err != nil || string(b) != `{"version":"2"}` {
				t.Fatalf("%s: %s %v", name, b, err)
			}
		}
	})

	// Verify original SillyTavern source files remain untouched
	if _, err := os.Stat(filepath.Join(stUser, "chats", "Aria", "session1.jsonl")); err != nil {
		t.Fatalf("source SillyTavern file was disturbed: %v", err)
	}

	// After completion, ShouldPromptMigration must return false so user is not nagged again
	if ShouldPromptMigration(vwData, DefaultUserHandle) {
		t.Fatalf("expected ShouldPromptMigration=false after completed import")
	}

	// Verify DismissMigration also suppresses future prompts on a fresh store
	vwData2 := filepath.Join(tmp, "voidwaifu-data-2")
	if _, err := OpenStore(vwData2, DefaultUserHandle); err != nil {
		t.Fatalf("OpenStore vwData2: %v", err)
	}
	if err := DismissMigration(vwData2); err != nil {
		t.Fatalf("DismissMigration: %v", err)
	}
	if ShouldPromptMigration(vwData2, DefaultUserHandle) {
		t.Fatalf("expected ShouldPromptMigration=false after dismiss")
	}
}

func TestGlobalExtensionsRequireLocalProfile(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"public/scripts/extensions/third-party/some-ext/manifest.json", "data/default-user/characters/card.png", "secrets.json"} {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	backups := filepath.Join(root, "data/backups")
	if err := os.MkdirAll(backups, 0755); err != nil {
		t.Fatal(err)
	}
	if _, ok := inspectUserDataDir(backups, root, "backups", "v1.12+"); ok {
		t.Fatal("shared files counted as local data")
	}
	var handles []string
	for _, c := range ScanSillyTavernDirs("", root) {
		if c.InstallDir == canonicalPath(root) {
			handles = append(handles, c.UserHandle)
			if c.Extensions != 1 {
				t.Fatal(c)
			}
		}
	}
	if len(handles) != 1 || handles[0] != DefaultUserHandle {
		t.Fatal(handles)
	}
}
