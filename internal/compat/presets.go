package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	defaultOpenAIMaxContext = 8192
	defaultOpenAIMaxTokens  = 1024
)

// PromptItem represents a single prompt entry inside a SillyTavern OpenAI/Chat Completion preset.
type PromptItem struct {
	Identifier        string `json:"identifier"`
	Name              string `json:"name"`
	SystemPrompt      bool   `json:"system_prompt,omitempty"`
	Enabled           *bool  `json:"enabled,omitempty"`
	Marker            bool   `json:"marker,omitempty"`
	Role              string `json:"role,omitempty"`
	Content           string `json:"content,omitempty"`
	InjectionPosition int    `json:"injection_position,omitempty"`
	InjectionDepth    int    `json:"injection_depth,omitempty"`
	InjectionOrder    int    `json:"injection_order,omitempty"`
	ForbidOverrides   bool   `json:"forbid_overrides,omitempty"`
}

// PromptOrderEntry toggles and orders a single prompt identifier inside a PromptOrderGroup.
type PromptOrderEntry struct {
	Identifier string `json:"identifier"`
	Enabled    bool   `json:"enabled"`
}

// PromptOrderGroup stores the prompt order list for a SillyTavern character_id slot (e.g., 100000 / 100001).
type PromptOrderGroup struct {
	CharacterID int                `json:"character_id"`
	Order       []PromptOrderEntry `json:"order"`
}

// OpenAIPreset represents a SillyTavern Chat Completion preset while preserving unknown fields in Raw.
type OpenAIPreset struct {
	Name                 string             `json:"-"`
	ChatCompletionSource string             `json:"chat_completion_source,omitempty"`
	OpenAIModel          string             `json:"openai_model,omitempty"`
	ClaudeModel          string             `json:"claude_model,omitempty"`
	GoogleModel          string             `json:"google_model,omitempty"`
	OpenRouterModel      string             `json:"openrouter_model,omitempty"`
	CustomModel          string             `json:"custom_model,omitempty"`
	CustomURL            string             `json:"custom_url,omitempty"`
	Temperature          float64            `json:"temperature"`
	FrequencyPenalty     float64            `json:"frequency_penalty"`
	PresencePenalty      float64            `json:"presence_penalty"`
	TopP                 float64            `json:"top_p"`
	TopK                 int                `json:"top_k"`
	TopA                 float64            `json:"top_a"`
	MinP                 float64            `json:"min_p"`
	RepetitionPenalty    float64            `json:"repetition_penalty"`
	MaxContext           int                `json:"openai_max_context"`
	MaxTokens            int                `json:"openai_max_tokens"`
	StreamOpenAI         bool               `json:"stream_openai"`
	Seed                 int                `json:"seed"`
	N                    int                `json:"n"`
	NewChatPrompt        string             `json:"new_chat_prompt,omitempty"`
	NewExampleChatPrompt string             `json:"new_example_chat_prompt,omitempty"`
	ContinueNudgePrompt  string             `json:"continue_nudge_prompt,omitempty"`
	ImpersonationPrompt  string             `json:"impersonation_prompt,omitempty"`
	GroupNudgePrompt     string             `json:"group_nudge_prompt,omitempty"`
	WIFormat             string             `json:"wi_format,omitempty"`
	ScenarioFormat       string             `json:"scenario_format,omitempty"`
	PersonalityFormat    string             `json:"personality_format,omitempty"`
	AssistantPrefill     string             `json:"assistant_prefill,omitempty"`
	SquashSystemMessages bool               `json:"squash_system_messages,omitempty"`
	Prompts              []PromptItem       `json:"prompts,omitempty"`
	PromptOrder          []PromptOrderGroup `json:"prompt_order,omitempty"`
	Raw                  map[string]any     `json:"-"`
}

// PresetStore manages SillyTavern OpenAI presets, category presets, and user settings.json.
type PresetStore struct {
	dirs       *UserDirectories
	settingsMu sync.Mutex
}

// NewPresetStore constructs a PresetStore backed by the user directories.
func NewPresetStore(dirs *UserDirectories) *PresetStore {
	return &PresetStore{dirs: dirs}
}

// ListOpenAI returns sorted OpenAI preset names (without the .json extension).
func (s *PresetStore) ListOpenAI() ([]string, error) {
	return listJSONBasenames(s.dirs.OpenAISettings)
}

// GetOpenAI loads and parses a SillyTavern OpenAI preset while preserving all unknown fields in Raw.
func (s *PresetStore) GetOpenAI(name string) (*OpenAIPreset, error) {
	fullPath, cleanName, err := resolveJSONFilePath(s.dirs.OpenAISettings, name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	var preset OpenAIPreset
	if err := json.Unmarshal(data, &preset); err != nil {
		return nil, fmt.Errorf("parse OpenAI preset %q: %w", cleanName, err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		raw = map[string]any{}
	}

	preset.Name = cleanName
	if preset.MaxContext <= 0 {
		preset.MaxContext = defaultOpenAIMaxContext
	}
	if preset.MaxTokens <= 0 {
		preset.MaxTokens = defaultOpenAIMaxTokens
	}
	if preset.N <= 0 {
		preset.N = 1
	}
	preset.Raw = raw
	return &preset, nil
}

// SaveOpenAI merges updated fields onto Raw so unknown SillyTavern preset fields are preserved losslessly.
func (s *PresetStore) SaveOpenAI(name string, preset *OpenAIPreset) error {
	if preset == nil {
		return errors.New("preset is nil")
	}
	fullPath, cleanName, err := resolveJSONFilePath(s.dirs.OpenAISettings, name)
	if err != nil {
		return err
	}

	var merged map[string]any
	if preset.Raw != nil {
		merged = deepCloneMap(preset.Raw)
	} else if existingBytes, err := os.ReadFile(fullPath); err == nil {
		_ = json.Unmarshal(existingBytes, &merged)
	}
	if merged == nil {
		merged = map[string]any{}
	}

	structBytes, err := json.Marshal(preset)
	if err != nil {
		return fmt.Errorf("marshal OpenAI preset %q: %w", cleanName, err)
	}
	var structMap map[string]any
	if err := json.Unmarshal(structBytes, &structMap); err != nil {
		return fmt.Errorf("convert OpenAI preset %q: %w", cleanName, err)
	}
	for k, v := range structMap {
		merged[k] = v
	}
	if preset.Prompts != nil {
		merged["prompts"] = preset.Prompts
	}
	if preset.PromptOrder != nil {
		merged["prompt_order"] = preset.PromptOrder
	}

	outBytes, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return fmt.Errorf("encode OpenAI preset %q: %w", cleanName, err)
	}
	if err := WriteFileAtomic(fullPath, outBytes, 0o644); err != nil {
		return err
	}
	preset.Name = cleanName
	preset.Raw = merged
	return nil
}

// ToMap returns the full lossless preset JSON object combining normalized typed fields with
// arbitrary SillyTavern preset fields (such as extensions.SPreset and custom post-processing).
func (p *OpenAIPreset) ToMap() map[string]any {
	if p == nil {
		return map[string]any{}
	}
	var merged map[string]any
	if p.Raw != nil {
		merged = deepCloneMap(p.Raw)
	} else {
		merged = map[string]any{}
	}
	if structBytes, err := json.Marshal(p); err == nil {
		var structMap map[string]any
		if json.Unmarshal(structBytes, &structMap) == nil {
			for k, v := range structMap {
				merged[k] = v
			}
		}
	}
	if p.Prompts != nil {
		merged["prompts"] = p.Prompts
	}
	if p.PromptOrder != nil {
		merged["prompt_order"] = p.PromptOrder
	}
	return merged
}

// DeleteOpenAI deletes an OpenAI preset file by name.
func (s *PresetStore) DeleteOpenAI(name string) error {
	fullPath, _, err := resolveJSONFilePath(s.dirs.OpenAISettings, name)
	if err != nil {
		return err
	}
	return os.Remove(fullPath)
}

// ListCategory lists preset names (without .json) in one of the allowed preset categories:
// textgen, instruct, context, sysprompt, reasoning.
func (s *PresetStore) ListCategory(category string) ([]string, error) {
	dir, err := s.categoryDir(category)
	if err != nil {
		return nil, err
	}
	return listJSONBasenames(dir)
}

// GetCategoryRaw loads a raw JSON preset object from an allowed preset category.
func (s *PresetStore) GetCategoryRaw(category, name string) (map[string]any, error) {
	dir, err := s.categoryDir(category)
	if err != nil {
		return nil, err
	}
	fullPath, cleanName, err := resolveJSONFilePath(dir, name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("parse %s preset %q: %w", category, cleanName, err)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, nil
}

// SaveCategoryRaw writes a raw JSON preset object atomically into an allowed preset category.
func (s *PresetStore) SaveCategoryRaw(category, name string, data map[string]any) error {
	dir, err := s.categoryDir(category)
	if err != nil {
		return err
	}
	fullPath, cleanName, err := resolveJSONFilePath(dir, name)
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	rawBytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s preset %q: %w", category, cleanName, err)
	}
	return WriteFileAtomic(fullPath, rawBytes, 0o644)
}

// GetSettings reads and parses the user's settings.json file.
func (s *PresetStore) GetSettings() (map[string]any, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.readSettingsUnlocked()
}

// SaveSettings atomically overwrites the user's settings.json file.
func (s *PresetStore) SaveSettings(settings map[string]any) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if settings == nil {
		settings = map[string]any{}
	}
	return s.writeSettingsUnlocked(settings)
}

// PatchSettings deep-merges patch into the user's settings.json atomically and returns the merged settings.
func (s *PresetStore) PatchSettings(patch map[string]any) (map[string]any, error) {
	return s.patchSettings(patch, false)
}

// SaveSTSettings accepts a complete extension_settings snapshot alongside partial settings.
func (s *PresetStore) SaveSTSettings(patch map[string]any) (map[string]any, error) {
	return s.patchSettings(patch, true)
}

func (s *PresetStore) patchSettings(patch map[string]any, replaceExtensions bool) (map[string]any, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	current, err := s.readSettingsUnlocked()
	if err != nil {
		return nil, err
	}
	if len(patch) > 0 {
		if _, ok := patch["extension_settings"].(map[string]any); ok && replaceExtensions {
			delete(current, "extension_settings")
		}
		deepMergeMaps(current, patch)
	}
	if err := s.writeSettingsUnlocked(current); err != nil {
		return nil, err
	}
	return deepCloneMap(current), nil
}

func (s *PresetStore) readSettingsUnlocked() (map[string]any, error) {
	data, err := os.ReadFile(s.dirs.SettingsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("parse settings.json: %w", err)
	}
	if settings == nil {
		settings = map[string]any{}
	}
	return settings, nil
}

func (s *PresetStore) writeSettingsUnlocked(settings map[string]any) error {
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings.json: %w", err)
	}
	return WriteFileAtomic(s.dirs.SettingsFile, data, 0o644)
}

func (s *PresetStore) categoryDir(category string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "textgen":
		return s.dirs.TextGenSettings, nil
	case "instruct":
		return s.dirs.Instruct, nil
	case "context":
		return s.dirs.Context, nil
	case "sysprompt":
		return s.dirs.SysPrompts, nil
	case "reasoning":
		return s.dirs.Reasoning, nil
	default:
		return "", fmt.Errorf("unsupported preset category: %q", category)
	}
}

func listJSONBasenames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(strings.ToLower(name), ".json") {
			names = append(names, name[:len(name)-len(".json")])
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names, nil
}

func resolveJSONFilePath(parentDir, name string) (string, string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", "", errors.New("preset name is empty")
	}
	if strings.ContainsAny(trimmed, "/\\") || trimmed == "." || trimmed == ".." {
		return "", "", fmt.Errorf("invalid preset name: %q", name)
	}
	stem := trimmed
	if strings.HasSuffix(strings.ToLower(stem), ".json") {
		stem = stem[:len(stem)-len(".json")]
	}
	cleanStem := SanitizeFilename(stem)
	if cleanStem == "" {
		return "", "", fmt.Errorf("invalid preset name: %q", name)
	}
	fullPath := filepath.Join(parentDir, cleanStem+".json")
	if !IsPathUnderParent(parentDir, fullPath) || fullPath == parentDir {
		return "", "", fmt.Errorf("preset path escapes storage root: %q", name)
	}
	return fullPath, cleanStem, nil
}

func deepMergeMaps(dst, patch map[string]any) {
	for k, v := range patch {
		if patchChild, ok := v.(map[string]any); ok {
			if dstChild, ok2 := dst[k].(map[string]any); ok2 && dstChild != nil {
				deepMergeMaps(dstChild, patchChild)
				continue
			}
			dst[k] = deepCloneMap(patchChild)
			continue
		}
		dst[k] = v
	}
}
