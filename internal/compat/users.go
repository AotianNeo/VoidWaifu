package compat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultUserHandle matches SillyTavern's default single-user directory name.
const DefaultUserHandle = "default-user"

// UserDirectories maps every directory inside a SillyTavern/VoidWaifu user data root.
// Directory names match SillyTavern 1:1 so existing data/ folders work seamlessly without migration.
type UserDirectories struct {
	Root            string
	Handle          string
	Characters      string
	Chats           string
	GroupChats      string
	Groups          string
	Worlds          string
	OpenAISettings  string
	TextGenSettings string
	Instruct        string
	Context         string
	SysPrompts      string
	Reasoning       string
	Extensions      string
	Themes          string
	Backups         string
	Thumbnails      string
	UserAvatars     string
	Backgrounds     string
	SettingsFile    string
	SecretsFile     string
}

// ResolveUserDirectories builds and ensures all standard SillyTavern-compatible user directories exist.
func ResolveUserDirectories(dataRoot string, handle string) (*UserDirectories, error) {
	if strings.TrimSpace(handle) == "" {
		handle = DefaultUserHandle
	}
	handle = SanitizeFilename(handle)
	userRoot := filepath.Join(dataRoot, handle)
	if !IsPathUnderParent(dataRoot, userRoot) {
		return nil, fmt.Errorf("invalid user handle: %s", handle)
	}

	dirs := &UserDirectories{
		Root:            userRoot,
		Handle:          handle,
		Characters:      filepath.Join(userRoot, "characters"),
		Chats:           filepath.Join(userRoot, "chats"),
		GroupChats:      filepath.Join(userRoot, "group chats"),
		Groups:          filepath.Join(userRoot, "groups"),
		Worlds:          filepath.Join(userRoot, "worlds"),
		OpenAISettings:  filepath.Join(userRoot, "OpenAI Settings"),
		TextGenSettings: filepath.Join(userRoot, "TextGen Settings"),
		Instruct:        filepath.Join(userRoot, "instruct"),
		Context:         filepath.Join(userRoot, "context"),
		SysPrompts:      filepath.Join(userRoot, "sysprompt"),
		Reasoning:       filepath.Join(userRoot, "reasoning"),
		Extensions:      filepath.Join(userRoot, "extensions"),
		Themes:          filepath.Join(userRoot, "themes"),
		Backups:         filepath.Join(userRoot, "backups"),
		Thumbnails:      filepath.Join(userRoot, "thumbnails"),
		UserAvatars:     filepath.Join(userRoot, "User Avatars"),
		Backgrounds:     filepath.Join(userRoot, "backgrounds"),
		SettingsFile:    filepath.Join(userRoot, "settings.json"),
		SecretsFile:     filepath.Join(userRoot, "secrets.json"),
	}

	for _, d := range []string{
		dirs.Root,
		dirs.Characters,
		dirs.Chats,
		dirs.GroupChats,
		dirs.Groups,
		dirs.Worlds,
		dirs.OpenAISettings,
		dirs.TextGenSettings,
		dirs.Instruct,
		dirs.Context,
		dirs.SysPrompts,
		dirs.Reasoning,
		dirs.Extensions, dirs.Themes,
		dirs.Backups,
		dirs.Thumbnails,
		dirs.UserAvatars,
		dirs.Backgrounds,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("create dir %s: %w", d, err)
		}
	}

	// Ensure settings.json exists with valid JSON object
	if _, err := os.Stat(dirs.SettingsFile); os.IsNotExist(err) {
		initial := map[string]any{
			"name1":            "User",
			"main_api":         "openai",
			"active_character": nil,
			"power_user": map[string]any{
				"chat_truncation": 0,
			},
			"world_info_settings": map[string]any{
				"world_info": map[string]any{
					"globalSelect": []string{},
				},
				"world_info_depth":  4,
				"world_info_budget": 25,
			},
		}
		if b, err := json.MarshalIndent(initial, "", "  "); err == nil {
			_ = WriteFileAtomic(dirs.SettingsFile, b, 0o644)
		}
	}

	// Seed default OpenAI preset & sample character if user has none and default/content exists
	seedDefaultContentIfEmpty(dirs)

	return dirs, nil
}

func seedDefaultContentIfEmpty(dirs *UserDirectories) {
	base := filepath.Join("default", "content")
	presetsBase := filepath.Join(base, "presets")

	copyDirIfEmpty(filepath.Join(presetsBase, "openai"), dirs.OpenAISettings, ".json")
	copyDirIfEmpty(filepath.Join(presetsBase, "textgen"), dirs.TextGenSettings, ".json")
	copyDirIfEmpty(filepath.Join(presetsBase, "instruct"), dirs.Instruct, ".json")
	copyDirIfEmpty(filepath.Join(presetsBase, "context"), dirs.Context, ".json")
	copyDirIfEmpty(filepath.Join(presetsBase, "sysprompt"), dirs.SysPrompts, ".json")
	copyDirIfEmpty(filepath.Join(presetsBase, "reasoning"), dirs.Reasoning, ".json")

	copyFileIfDirEmpty(filepath.Join(base, "default_Seraphina.png"), dirs.Characters, "Seraphina.png", ".png")
	copyFileIfDirEmpty(filepath.Join(base, "Eldoria.json"), dirs.Worlds, "Eldoria.json", ".json")
}

func copyFileIfDirEmpty(srcFile, dstDir, dstName, ext string) {
	if hasFileWithExt(dstDir, ext) {
		return
	}
	data, err := os.ReadFile(srcFile)
	if err != nil {
		return
	}
	dstPath := filepath.Join(dstDir, dstName)
	if !IsPathUnderParent(dstDir, dstPath) {
		return
	}
	_ = WriteFileAtomic(dstPath, data, 0o644)
}

func hasFileWithExt(dir, ext string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	lowerExt := strings.ToLower(ext)
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), lowerExt) {
			return true
		}
	}
	return false
}

func copyDirIfEmpty(srcDir, dstDir, ext string) {
	srcEntries, err := os.ReadDir(srcDir)
	if err != nil || len(srcEntries) == 0 {
		return
	}
	if hasFileWithExt(dstDir, ext) {
		return
	}
	lowerExt := strings.ToLower(ext)
	for _, e := range srcEntries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), lowerExt) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err != nil {
			continue
		}
		_ = WriteFileAtomic(filepath.Join(dstDir, e.Name()), data, 0o644)
	}
}
