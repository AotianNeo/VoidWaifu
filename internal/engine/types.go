package engine

import (
	"net/http"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/llm"
)

// ExtensionPrompt mirrors SillyTavern's setExtensionPrompt() entry structure.
type ExtensionPrompt struct {
	Value    string `json:"value"`
	Position int    `json:"position"`        // -1=none, 0=in_prompt, 1=in_chat, 2=before_prompt
	Depth    int    `json:"depth"`           // 0 = after last message, negative defaults to 4
	Scan     bool   `json:"scan,omitempty"`  // include in World Info keyword scan
	Role     int    `json:"role,omitempty"`  // 0=system, 1=user, 2=assistant
	Order    int    `json:"order,omitempty"` // sorted ascending, then by key
}

// PromptBuildRequest configures SillyTavern-compatible prompt assembly for a single turn.
type PromptBuildRequest struct {
	RawMode          bool                       `json:"raw_mode,omitempty"`
	RawMessages      []llm.Message              `json:"raw_messages,omitempty"`
	SystemPrompt     string                     `json:"system_prompt,omitempty"`
	Character        *compat.CharacterCard      `json:"character,omitempty"`
	Preset           *compat.OpenAIPreset       `json:"preset,omitempty"`
	SkipWorldInfo    bool                       `json:"skip_world_info,omitempty"`
	Worlds           []*compat.WorldInfoBook    `json:"worlds,omitempty"`
	History          []compat.ChatMessage       `json:"history,omitempty"`
	UserMessage      string                     `json:"user_message,omitempty"`
	UserName         string                     `json:"user_name,omitempty"`
	Persona          string                     `json:"persona,omitempty"`
	AuthorNote       string                     `json:"author_note,omitempty"`
	AuthorNoteDepth  int                        `json:"author_note_depth,omitempty"`
	ChatOverride     []compat.ChatMessage       `json:"chat_override,omitempty"`
	ExtensionPrompts map[string]ExtensionPrompt `json:"extension_prompts,omitempty"`
	MaxContext       int                        `json:"max_context,omitempty"`
	MaxTokens        int                        `json:"max_tokens,omitempty"`
	WorldScanDepth   int                        `json:"world_scan_depth,omitempty"`
	WorldTokenBudget int                        `json:"world_token_budget,omitempty"`
	WorldCaseSens    bool                       `json:"world_case_sensitive,omitempty"`
	WorldWholeWords  bool                       `json:"world_match_whole_words,omitempty"`
}

// PromptBuildResult contains the final assembled messages and context window accounting.
type PromptBuildResult struct {
	Messages        []llm.Message           `json:"messages"`
	MatchedWorlds   []compat.WorldScanMatch `json:"matched_worlds"`
	EstimatedTokens int                     `json:"estimated_tokens"`
	DroppedHistory  int                     `json:"dropped_history"`
	MaxContext      int                     `json:"max_context"`
	MaxTokens       int                     `json:"max_tokens"`
	HistoryIncluded int                     `json:"history_included"`
}

// ExecOptions defines the parameters for a headless VoidWaifu execution turn.
type ExecOptions struct {
	RawMode                    bool                       `json:"raw_mode,omitempty"`
	RawMessages                []llm.Message              `json:"raw_messages,omitempty"`
	SystemPrompt               string                     `json:"system_prompt,omitempty"`
	Character                  string                     `json:"character"`
	ChatFile                   string                     `json:"chat_file,omitempty"`
	Prompt                     string                     `json:"prompt,omitempty"`
	Preset                     string                     `json:"preset,omitempty"`
	SkipWorldInfo              bool                       `json:"skip_world_info,omitempty"`
	Worlds                     []string                   `json:"worlds,omitempty"`
	Provider                   string                     `json:"provider,omitempty"`
	Model                      string                     `json:"model,omitempty"`
	BaseURL                    string                     `json:"base_url,omitempty"`
	APIKey                     string                     `json:"api_key,omitempty"`
	Temperature                *float64                   `json:"temperature,omitempty"`
	TopP                       *float64                   `json:"top_p,omitempty"`
	MaxTokens                  int                        `json:"max_tokens,omitempty"`
	MaxContext                 int                        `json:"max_context,omitempty"`
	FrequencyPenalty           *float64                   `json:"frequency_penalty,omitempty"`
	PresencePenalty            *float64                   `json:"presence_penalty,omitempty"`
	Stop                       []string                   `json:"stop,omitempty"`
	Stream                     *bool                      `json:"stream,omitempty"`
	Transport                  string                     `json:"transport,omitempty"`
	Sandbox                    string                     `json:"sandbox,omitempty"`
	WorkDir                    string                     `json:"work_dir,omitempty"`
	ReasoningEffort            string                     `json:"reasoning_effort,omitempty"`
	UserName                   string                     `json:"user_name,omitempty"`
	Persona                    string                     `json:"persona,omitempty"`
	AuthorNote                 string                     `json:"author_note,omitempty"`
	AuthorNoteDepth            int                        `json:"author_note_depth,omitempty"`
	ChatOverride               []compat.ChatMessage       `json:"chat_override,omitempty"`
	ChatOverrideIncludesPrompt bool                       `json:"chat_override_includes_prompt,omitempty"`
	ExtensionPrompts           map[string]ExtensionPrompt `json:"extension_prompts,omitempty"`
	DryRun                     bool                       `json:"dry_run,omitempty"`
	Ephemeral                  bool                       `json:"ephemeral,omitempty"`
	OutputLastMessage          string                     `json:"output_last_message,omitempty"`
	ExtraHeaders               map[string]string          `json:"extra_headers,omitempty"`
	UIContext                  *agent.UIContext           `json:"ui_context,omitempty"`
	MaxActionSteps             int                        `json:"max_action_steps,omitempty"` // <= 0 means unlimited
}

// Event is a Codex-CLI-style structured lifecycle event emitted during turn execution.
type Event struct {
	Type      string         `json:"type"`
	TurnID    string         `json:"turn_id,omitempty"`
	Timestamp string         `json:"timestamp"`
	Data      map[string]any `json:"data,omitempty"`
}

// ExecResult summarizes the completed execution turn and persistence status.
type ExecResult struct {
	TurnID          string               `json:"turn_id"`
	Character       string               `json:"character"`
	CharacterAvatar string               `json:"character_avatar,omitempty"`
	ChatFile        string               `json:"chat_file,omitempty"`
	Preset          string               `json:"preset,omitempty"`
	Provider        string               `json:"provider"`
	Model           string               `json:"model"`
	RoutedVia       string               `json:"routed_via,omitempty"`
	Content         string               `json:"content"`
	Reasoning       string               `json:"reasoning,omitempty"`
	ToolEvents      []string             `json:"tool_events,omitempty"`
	ToolCalls       []llm.ToolCall       `json:"tool_calls,omitempty"`
	Actions         []agent.ActionRecord `json:"actions,omitempty"`
	FinishReason    string               `json:"finish_reason,omitempty"`
	Usage           llm.Usage            `json:"usage"`
	DurationMs      int64                `json:"duration_ms"`
	Saved           bool                 `json:"saved"`
	DryRun          bool                 `json:"dry_run,omitempty"`
	Prompt          *PromptBuildResult   `json:"prompt,omitempty"`
}

// Engine orchestrates prompt compilation, streaming LLM generation, chat persistence, and JSON-RPC execution.
type Engine struct {
	Config     *config.Config
	Store      *compat.Store
	LLM        *llm.Client
	EventBus   *agent.EventBus
	APIHandler func() http.Handler
}

// NewEngine creates a VoidWaifu execution engine backed by the given config, compat store, and LLM client.
func NewEngine(cfg *config.Config, store *compat.Store, llmClient *llm.Client) *Engine {
	if llmClient == nil {
		proxyURL := ""
		if cfg != nil && cfg.RequestProxyEnabled {
			proxyURL = cfg.RequestProxyURL
		}
		llmClient = llm.NewClient(proxyURL)
	}
	return &Engine{
		Config: cfg,
		Store:  store,
		LLM:    llmClient,
	}
}
