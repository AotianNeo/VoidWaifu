package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// SecretEntry represents a single API key entry in SillyTavern's multi-key secrets.json format.
type SecretEntry struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Value  string `json:"value"`
	Active bool   `json:"active"`
}

// SecretSummary exposes safe masked metadata for configured secrets without revealing plaintext values.
type SecretSummary struct {
	Key    string `json:"key"`
	ID     string `json:"id,omitempty"`
	Label  string `json:"label,omitempty"`
	Masked string `json:"masked"`
	Active bool   `json:"active"`
	Source string `json:"source"`
}

// SecretStore manages API keys in dirs.SecretsFile (0600 permissions) with environment fallbacks.
type SecretStore struct {
	dirs *UserDirectories
	mu   sync.RWMutex
}

// NewSecretStore creates a SecretStore backed by dirs.SecretsFile.
func NewSecretStore(dirs *UserDirectories) *SecretStore {
	return &SecretStore{dirs: dirs}
}

type envSecretMapping struct {
	canonicalKey string
	aliases      []string
	envVars      []string
}

var secretEnvFallbacks = []envSecretMapping{
	{
		canonicalKey: "api_key_openai",
		aliases:      []string{"api_key_openai", "openai"},
		envVars:      []string{"OPENAI_API_KEY"},
	},
	{
		canonicalKey: "api_key_claude",
		aliases:      []string{"api_key_claude", "claude", "anthropic", "api_key_anthropic"},
		envVars:      []string{"ANTHROPIC_API_KEY"},
	},
	{
		canonicalKey: "api_key_makersuite",
		aliases:      []string{"api_key_makersuite", "api_key_gemini", "makersuite", "gemini", "google"},
		envVars:      []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"},
	},
	{
		canonicalKey: "api_key_openrouter",
		aliases:      []string{"api_key_openrouter", "openrouter"},
		envVars:      []string{"OPENROUTER_API_KEY"},
	},
	{
		canonicalKey: "api_key_deepseek",
		aliases:      []string{"api_key_deepseek", "deepseek"},
		envVars:      []string{"DEEPSEEK_API_KEY"},
	},
	{
		canonicalKey: "api_key_mistralai",
		aliases:      []string{"api_key_mistralai", "mistralai", "mistral"},
		envVars:      []string{"MISTRAL_API_KEY"},
	},
	{
		canonicalKey: "api_key_groq",
		aliases:      []string{"api_key_groq", "groq"},
		envVars:      []string{"GROQ_API_KEY"},
	},
	{
		canonicalKey: "api_key_xai",
		aliases:      []string{"api_key_xai", "xai"},
		envVars:      []string{"XAI_API_KEY"},
	},
	{
		canonicalKey: "api_key_togetherai",
		aliases:      []string{"api_key_togetherai", "togetherai"},
		envVars:      []string{"TOGETHER_API_KEY"},
	},
	{
		canonicalKey: "api_key_cohere",
		aliases:      []string{"api_key_cohere", "cohere"},
		envVars:      []string{"COHERE_API_KEY"},
	},
	{
		canonicalKey: "api_key_perplexity",
		aliases:      []string{"api_key_perplexity", "perplexity"},
		envVars:      []string{"PERPLEXITY_API_KEY"},
	},
}

// GetActive resolves the active secret value for key from secrets.json (supporting both flat strings
// and multi-key arrays), falling back to standard provider environment variables.
func (s *SecretStore) GetActive(key string) string {
	trimmedKey := strings.TrimSpace(key)
	if trimmedKey == "" || trimmedKey == "_migrated" {
		return ""
	}

	s.mu.RLock()
	rawMap, err := s.readRawUnlocked()
	s.mu.RUnlock()

	if err == nil && rawMap != nil {
		if val := extractActiveFromRaw(rawMap, trimmedKey); val != "" {
			return val
		}
		if canonical := canonicalKeyForAlias(trimmedKey); canonical != "" && canonical != trimmedKey {
			if val := extractActiveFromRaw(rawMap, canonical); val != "" {
				return val
			}
		}
	}

	if envVal, _ := lookupEnvSecret(trimmedKey); envVal != "" {
		return envVal
	}
	return ""
}

// Set stores or updates a secret under key in SillyTavern's multi-key format and writes secrets.json with 0600 mode.
func (s *SecretStore) Set(key, value, label string) error {
	trimmedKey := strings.TrimSpace(key)
	if trimmedKey == "" || trimmedKey == "_migrated" {
		return fmt.Errorf("invalid secret key: %q", key)
	}
	trimmedVal := strings.TrimSpace(value)
	if trimmedVal == "" {
		return errors.New("secret value cannot be empty")
	}
	trimmedLabel := strings.TrimSpace(label)
	if trimmedLabel == "" {
		trimmedLabel = "Default"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rawMap, err := s.readRawUnlocked()
	if err != nil {
		return err
	}
	rawMap["_migrated"] = true

	existing := parseRawSecretEntries(rawMap[trimmedKey])
	updated := false
	for i := range existing {
		existing[i].Active = false
		if strings.EqualFold(existing[i].Label, trimmedLabel) {
			existing[i].Value = trimmedVal
			existing[i].Active = true
			if existing[i].ID == "" {
				existing[i].ID = RandomHex(8)
			}
			updated = true
		}
	}
	if !updated {
		existing = append(existing, SecretEntry{
			ID:     RandomHex(8),
			Label:  trimmedLabel,
			Value:  trimmedVal,
			Active: true,
		})
	}

	rawMap[trimmedKey] = existing
	return s.writeRawUnlocked(rawMap)
}

// Delete removes all stored secret entries for key from secrets.json (preserving 0600 permissions).
func (s *SecretStore) Delete(key string) error {
	trimmedKey := strings.TrimSpace(key)
	if trimmedKey == "" || trimmedKey == "_migrated" {
		return fmt.Errorf("invalid secret key: %q", key)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := os.Stat(s.dirs.SecretsFile); os.IsNotExist(err) {
		return nil
	}
	rawMap, err := s.readRawUnlocked()
	if err != nil {
		return err
	}
	delete(rawMap, trimmedKey)
	return s.writeRawUnlocked(rawMap)
}

// ListSummaries returns masked summaries of all configured secrets (file and active env fallbacks).
// Plaintext secret values are never returned.
func (s *SecretStore) ListSummaries() ([]SecretSummary, error) {
	s.mu.RLock()
	rawMap, err := s.readRawUnlocked()
	s.mu.RUnlock()
	if err != nil {
		return nil, err
	}

	summaries := make([]SecretSummary, 0)
	hasActiveFileKey := make(map[string]bool)

	for k, v := range rawMap {
		if k == "_migrated" || strings.HasPrefix(k, "_") {
			continue
		}
		entries := parseRawSecretEntries(v)
		for _, e := range entries {
			if strings.TrimSpace(e.Value) == "" {
				continue
			}
			if e.Active {
				hasActiveFileKey[k] = true
			}
			summaries = append(summaries, SecretSummary{
				Key:    k,
				ID:     e.ID,
				Label:  e.Label,
				Masked: MaskSecret(e.Value),
				Active: e.Active,
				Source: "file",
			})
		}
	}

	for _, mapping := range secretEnvFallbacks {
		if hasActiveFileKey[mapping.canonicalKey] {
			continue
		}
		for _, envName := range mapping.envVars {
			if val := strings.TrimSpace(os.Getenv(envName)); val != "" {
				summaries = append(summaries, SecretSummary{
					Key:    mapping.canonicalKey,
					Label:  envName,
					Masked: MaskSecret(val),
					Active: true,
					Source: "env",
				})
				break
			}
		}
	}

	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Key != summaries[j].Key {
			return summaries[i].Key < summaries[j].Key
		}
		if summaries[i].Active != summaries[j].Active {
			return summaries[i].Active
		}
		return summaries[i].Label < summaries[j].Label
	})

	return summaries, nil
}

// MaskSecret masks a secret string for safe display (e.g., "sk-...1234" or "****" for short values).
func MaskSecret(val string) string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= 8 {
		return "****"
	}
	return string(runes[:3]) + "..." + string(runes[len(runes)-4:])
}

func (s *SecretStore) readRawUnlocked() (map[string]any, error) {
	data, err := os.ReadFile(s.dirs.SecretsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]any{}, nil
	}
	var rawMap map[string]any
	if err := json.Unmarshal(data, &rawMap); err != nil {
		return nil, fmt.Errorf("parse secrets.json: %w", err)
	}
	if rawMap == nil {
		rawMap = map[string]any{}
	}
	return rawMap, nil
}

func (s *SecretStore) writeRawUnlocked(rawMap map[string]any) error {
	data, err := json.MarshalIndent(rawMap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal secrets.json: %w", err)
	}
	return WriteFileAtomic(s.dirs.SecretsFile, data, 0o600)
}

func extractActiveFromRaw(rawMap map[string]any, key string) string {
	val, ok := rawMap[key]
	if !ok || val == nil {
		return ""
	}
	entries := parseRawSecretEntries(val)
	var firstNonEmpty string
	for _, e := range entries {
		v := strings.TrimSpace(e.Value)
		if v == "" {
			continue
		}
		if e.Active {
			return v
		}
		if firstNonEmpty == "" {
			firstNonEmpty = v
		}
	}
	return firstNonEmpty
}

func parseRawSecretEntries(raw any) []SecretEntry {
	switch t := raw.(type) {
	case string:
		v := strings.TrimSpace(t)
		if v == "" {
			return nil
		}
		return []SecretEntry{
			{
				ID:     "default",
				Label:  "Default",
				Value:  v,
				Active: true,
			},
		}
	case []SecretEntry:
		out := make([]SecretEntry, len(t))
		copy(out, t)
		return out
	case []any:
		out := make([]SecretEntry, 0, len(t))
		for _, item := range t {
			m, ok := item.(map[string]any)
			if !ok || m == nil {
				continue
			}
			val, _ := m["value"].(string)
			val = strings.TrimSpace(val)
			if val == "" {
				continue
			}
			id, _ := m["id"].(string)
			label, _ := m["label"].(string)
			active, _ := m["active"].(bool)
			out = append(out, SecretEntry{
				ID:     id,
				Label:  label,
				Value:  val,
				Active: active,
			})
		}
		return out
	default:
		return nil
	}
}

func canonicalKeyForAlias(key string) string {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, mapping := range secretEnvFallbacks {
		for _, alias := range mapping.aliases {
			if alias == lower {
				return mapping.canonicalKey
			}
		}
	}
	return ""
}

func lookupEnvSecret(key string) (string, string) {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, mapping := range secretEnvFallbacks {
		matched := false
		for _, alias := range mapping.aliases {
			if alias == lower {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		for _, envName := range mapping.envVars {
			if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
				return v, envName
			}
		}
		return "", ""
	}
	return "", ""
}
