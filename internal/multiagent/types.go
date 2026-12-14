package multiagent

import (
	"strings"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
)

// AgentDriver identifies the execution backend powering a room participant.
type AgentDriver string

const (
	DriverLLM    AgentDriver = "llm"    // VoidWaifu native LLM + Character Card + Preset + World Info
	DriverClaude AgentDriver = "claude" // Claude Code CLI (`claude -p ... --output-format stream-json`)
	DriverCodex  AgentDriver = "codex"  // OpenAI Codex CLI (`codex exec --json ...`)
	DriverAgy    AgentDriver = "agy"    // Antigravity CLI (`agy ...`)
	DriverGrok   AgentDriver = "grok"   // Grok CLI (`grok --output-format streaming-json ...`)
)

// OrchestrationMode controls how the master engine selects speakers and paces turns in a room.
type OrchestrationMode string

const (
	ModeRoundRobin OrchestrationMode = "round_robin"
	ModeNatural    OrchestrationMode = "natural"    // @mention + keyword + talkativeness
	ModeAutonomous OrchestrationMode = "autonomous" // multi-round agent-to-agent dialogue
	ModeManual     OrchestrationMode = "manual"     // only specifically requested agent speaks
)

// Standard lifecycle event types emitted through RoomEvent.Type.
const (
	EventRoomStarted          = "room.started"
	EventAgentTurnStarted     = "agent.turn.started"
	EventAgentDelta           = "agent.delta"
	EventAgentActionStarted   = "agent.action.started"
	EventAgentActionCompleted = "agent.action.completed"
	EventAgentUIRefresh       = "agent.ui_refresh"
	EventAgentTurnCompleted   = "agent.turn.completed"
	EventRoomSaved            = "room.saved"
	EventRoomCompleted        = "room.completed"
	EventError                = "error"
)

const (
	DefaultMaxAutoRounds = 4
	MaxAllowedRounds     = 20
	DefaultTalkativeness = 0.5
)

// defaultAgentColors provides vibrant, high-contrast badge accents assigned automatically when unset.
var defaultAgentColors = []string{
	"#00F0FF",
	"#FF2A85",
	"#A855F7",
	"#22C55E",
	"#F59E0B",
	"#38BDF8",
	"#FB7185",
	"#34D399",
}

// AgentParticipant represents a single autonomous or persona-backed agent inside a multi-agent room.
type AgentParticipant struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Driver        AgentDriver `json:"driver"`                  // llm, claude, codex, agy, grok
	Character     string      `json:"character,omitempty"`     // optional SillyTavern character avatar/name
	SystemPrompt  string      `json:"system_prompt,omitempty"` // optional role/persona override
	Provider      string      `json:"provider,omitempty"`      // for llm driver: openai/anthropic/google/openrouter/deepseek/ollama/custom
	Model         string      `json:"model,omitempty"`
	BaseURL       string      `json:"base_url,omitempty"`
	Preset        string      `json:"preset,omitempty"`
	Worlds        []string    `json:"worlds,omitempty"`
	Color         string      `json:"color,omitempty"`         // accent hex for UI badge e.g. "#00F0FF", "#FF2A85"
	Talkativeness float64     `json:"talkativeness,omitempty"` // 0.0-1.0 for natural mode
	Enabled       bool        `json:"enabled"`
	Binary        string      `json:"binary,omitempty"` // optional validated binary name (must match strict driver allow-list)
}

// Room defines a multi-agent orchestration space persisted in SillyTavern's groups/ directory
// with its dialogue transcript stored in group chats/<chat_id>.jsonl.
type Room struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Description    string             `json:"description,omitempty"`
	Mode           OrchestrationMode  `json:"mode"`
	Members        []string           `json:"members"` // SillyTavern group compat (character avatars)
	Agents         []AgentParticipant `json:"voidwaifu_agents"`
	Worlds         []string           `json:"worlds,omitempty"` // Room-wide shared World Info books
	ChatID         string             `json:"chat_id"`
	MaxAutoRounds  int                `json:"max_auto_rounds"` // safety cap (default 4, max 20)
	AllowSelfReply bool               `json:"allow_self_reply"`
	WorkDir        string             `json:"work_dir,omitempty"`
	Sandbox        string             `json:"sandbox,omitempty"`
	CreatedAt      string             `json:"created_at"`
	UpdatedAt      string             `json:"updated_at"`
}

// RoomMessage extends SillyTavern's ChatMessage with multi-agent provenance metadata.
type RoomMessage struct {
	compat.ChatMessage
	AgentID string      `json:"agent_id,omitempty"`
	Driver  AgentDriver `json:"driver,omitempty"`
}

// RunOptions configures a single orchestrated multi-agent execution run against a room.
type RunOptions struct {
	RoomID           string            `json:"room_id"`
	Prompt           string            `json:"prompt,omitempty"` // optional user message to inject before agents speak
	UserName         string            `json:"user_name,omitempty"`
	Mode             OrchestrationMode `json:"mode,omitempty"`            // optional override
	TargetAgentID    string            `json:"target_agent_id,omitempty"` // force a specific agent to speak next
	Rounds           int               `json:"rounds,omitempty"`          // number of agent turns (1..20)
	DryRun           bool              `json:"dry_run,omitempty"`
	Ephemeral        bool              `json:"ephemeral,omitempty"`
	ProviderOverride string            `json:"provider_override,omitempty"`
	ModelOverride    string            `json:"model_override,omitempty"`
	BaseURLOverride  string            `json:"base_url_override,omitempty"`
	APIKeyOverride   string            `json:"api_key_override,omitempty"`
	WorkDir          string            `json:"work_dir,omitempty"`
	Sandbox          string            `json:"sandbox,omitempty"`
	UIContext        *agent.UIContext  `json:"ui_context,omitempty"`
	MaxActionSteps   int               `json:"max_action_steps,omitempty"` // <= 0 means unlimited
}

// RoomEvent is a structured streaming event emitted during a multi-agent orchestration run.
type RoomEvent struct {
	Type      string `json:"type"` // room.started, agent.turn.started, agent.delta, agent.turn.completed, room.saved, room.completed, error
	Timestamp string `json:"timestamp"`
	RoomID    string `json:"room_id"`
	Round     int    `json:"round,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	Driver    string `json:"driver,omitempty"`
	Data      any    `json:"data,omitempty"`
}

// AgentTurnSummary captures the output and telemetry of one agent's turn in a run.
type AgentTurnSummary struct {
	Round      int         `json:"round"`
	AgentID    string      `json:"agent_id"`
	AgentName  string      `json:"agent_name"`
	Driver     AgentDriver `json:"driver"`
	Model      string      `json:"model,omitempty"`
	Content    string               `json:"content"`
	Reasoning  string               `json:"reasoning,omitempty"`
	ToolEvents []string             `json:"tool_events,omitempty"`
	Actions    []agent.ActionRecord `json:"actions,omitempty"`
	DurationMs int64                `json:"duration_ms"`
	Usage      llm.Usage            `json:"usage,omitempty"`
}

// RunResult summarizes a completed multi-agent orchestration run.
type RunResult struct {
	RoomID     string             `json:"room_id"`
	ChatID     string             `json:"chat_id"`
	Turns      []AgentTurnSummary `json:"turns"`
	Saved      bool               `json:"saved"`
	DurationMs int64              `json:"duration_ms"`
}

// NormalizeDriver canonicalizes an AgentDriver value, defaulting empty strings to DriverLLM.
func NormalizeDriver(d AgentDriver) AgentDriver {
	switch AgentDriver(strings.ToLower(strings.TrimSpace(string(d)))) {
	case "", DriverLLM:
		return DriverLLM
	case DriverClaude:
		return DriverClaude
	case DriverCodex:
		return DriverCodex
	case DriverAgy:
		return DriverAgy
	case DriverGrok:
		return DriverGrok
	default:
		return AgentDriver(strings.ToLower(strings.TrimSpace(string(d))))
	}
}

// IsValidDriver reports whether d is one of the supported agent drivers.
func IsValidDriver(d AgentDriver) bool {
	switch NormalizeDriver(d) {
	case DriverLLM, DriverClaude, DriverCodex, DriverAgy, DriverGrok:
		return true
	default:
		return false
	}
}

// NormalizeMode canonicalizes an OrchestrationMode, defaulting unknown or empty values to ModeRoundRobin.
func NormalizeMode(m OrchestrationMode) OrchestrationMode {
	switch OrchestrationMode(strings.ToLower(strings.TrimSpace(string(m)))) {
	case ModeRoundRobin:
		return ModeRoundRobin
	case ModeNatural:
		return ModeNatural
	case ModeAutonomous:
		return ModeAutonomous
	case ModeManual:
		return ModeManual
	default:
		return ModeRoundRobin
	}
}
