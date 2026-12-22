package llm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ContentPart represents a text or image segment in a multimodal message.
type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

// Message represents a single chat message in provider-neutral form.
type Message struct {
	ToolCallID   string        `json:"tool_call_id,omitempty"`
	ToolCalls    []ToolCall    `json:"tool_calls,omitempty"`
	ContentParts []ContentPart `json:"-"`
	Role         string        `json:"role"`
	Content      string        `json:"content"`
	Name         string        `json:"name,omitempty"`
}

type ToolCall struct {
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type"`
	Function ToolFunctionCall `json:"function"`
}
type ToolFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type ToolDefinition struct {
	Type     string          `json:"type"`
	Function ToolFunctionDef `json:"function"`
}
type ToolFunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// GenerateRequest configures a CLI-routed LLM completion call.
type GenerateRequest struct {
	Tools             []ToolDefinition  `json:"tools,omitempty"`
	ToolChoice        any               `json:"tool_choice,omitempty"`
	ResponseToolName  string            `json:"-"`
	ResponseToolField string            `json:"-"`
	PassthroughMode   bool              `json:"-"`
	Provider          string            `json:"provider"`
	BaseURL           string            `json:"base_url,omitempty"`
	APIKey            string            `json:"-"`
	Model             string            `json:"model"`
	Messages          []Message         `json:"messages"`
	Temperature       *float64          `json:"temperature,omitempty"`
	TopP              *float64          `json:"top_p,omitempty"`
	MaxTokens         int               `json:"max_tokens,omitempty"`
	FrequencyPenalty  *float64          `json:"frequency_penalty,omitempty"`
	PresencePenalty   *float64          `json:"presence_penalty,omitempty"`
	Stop              []string          `json:"stop,omitempty"`
	Stream            bool              `json:"stream"`
	Transport         string            `json:"transport,omitempty"`
	Sandbox           string            `json:"sandbox,omitempty"`
	WorkDir           string            `json:"work_dir,omitempty"`
	ReasoningEffort   string            `json:"reasoning_effort,omitempty"`
	ExtraHeaders      map[string]string `json:"extra_headers,omitempty"`
}

// Usage reports token accounting returned by a CLI execution engine.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// StreamDelta represents one incremental update emitted during generation.
type StreamDelta struct {
	Content      string `json:"content,omitempty"`
	Reasoning    string `json:"reasoning,omitempty"`
	ToolEvent    string `json:"tool_event,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
}

// GenerateResult captures the aggregated completion output and telemetry.
type GenerateResult struct {
	Content      string     `json:"content"`
	Reasoning    string     `json:"reasoning,omitempty"`
	ToolCalls    []ToolCall `json:"tool_calls,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
	Model        string     `json:"model,omitempty"`
	RoutedVia    string     `json:"routed_via,omitempty"`
	Usage        Usage      `json:"usage"`
	DurationMs   int64      `json:"duration_ms"`
}

// ModelInfo describes a model supported by a CLI execution engine.
type ModelInfo struct {
	ID       string `json:"id"`
	OwnedBy  string `json:"owned_by,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// Client executes LLM completions exclusively through allow-listed local CLI agent engines
// (codex, claude, grok, agy) with zero direct HTTP API calls.
type Client struct {
	// ProxyURL, when non-empty, is passed to child CLI processes via HTTP_PROXY and HTTPS_PROXY.
	ProxyURL string
	// BinaryResolver optionally overrides allow-listed PATH lookup for deterministic unit tests.
	BinaryResolver func(engine string) (string, error)
}

// NewClient constructs a CLI-backed LLM execution client with optional proxy forwarding.
func NewClient(proxyURL string) *Client {
	return &Client{
		ProxyURL: strings.TrimSpace(proxyURL),
	}
}

// NormalizeProvider maps provider aliases to canonical provider identifiers.
func NormalizeProvider(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "openai", "oai", "openai-compatible":
		return "openai"
	case "codex", "codex-cli":
		return "codex"
	case "anthropic", "claude", "anthropic-compatible":
		return "anthropic"
	case "claude-cli", "claude-code":
		return "claude-cli"
	case "grok", "grok-cli", "xai":
		return "grok-cli"
	case "agy", "agy-cli":
		return "agy-cli"
	case "google", "gemini", "makersuite", "googleai", "palm":
		return "google"
	case "openrouter":
		return "openrouter"
	case "deepseek":
		return "deepseek"
	case "ollama":
		return "ollama"
	case "custom":
		return "custom"
	default:
		return "custom"
	}
}

// ResolveCLIEngine maps every provider strictly to its backing CLI execution engine binary:
//   - openai / codex / openrouter / deepseek / ollama / custom -> "codex"
//   - anthropic / claude / claude-cli                          -> "claude"
//   - grok / grok-cli / xai                                    -> "grok"
//   - agy / agy-cli / google / gemini / makersuite             -> "agy"
func ResolveCLIEngine(provider string) string {
	switch NormalizeProvider(provider) {
	case "anthropic", "claude-cli":
		return "claude"
	case "grok-cli":
		return "grok"
	case "agy-cli", "google":
		return "agy"
	default:
		return "codex"
	}
}

// IsCLIProvider reports whether provider runs via a local CLI agent engine.
// VoidWaifu executes all providers strictly through CLI engines.
func IsCLIProvider(provider string) bool {
	return ResolveCLIEngine(provider) != ""
}

// DefaultBaseURL returns the canonical API base URL for providers that forward endpoint overrides.
func DefaultBaseURL(provider string) string {
	switch NormalizeProvider(provider) {
	case "openai":
		return "https://api.openai.com/v1"
	case "anthropic":
		return "https://api.anthropic.com/v1"
	case "google":
		return "https://generativelanguage.googleapis.com/v1beta"
	case "openrouter":
		return "https://openrouter.ai/api/v1"
	case "deepseek":
		return "https://api.deepseek.com/v1"
	case "ollama":
		return "http://127.0.0.1:11434/v1"
	default:
		return ""
	}
}

// SecretKeyForProvider maps a provider to its SillyTavern secrets.json key name.
func SecretKeyForProvider(provider string) string {
	switch NormalizeProvider(provider) {
	case "openai":
		return "api_key_openai"
	case "anthropic":
		return "api_key_claude"
	case "google":
		return "api_key_makersuite"
	case "openrouter":
		return "api_key_openrouter"
	case "deepseek":
		return "api_key_deepseek"
	case "grok-cli":
		return "api_key_xai"
	case "custom":
		return "api_key_custom"
	case "codex", "claude-cli", "agy-cli", "ollama":
		return ""
	default:
		return "api_key_custom"
	}
}

func (c *Client) resolveEngineBinary(engine, provider string) (string, error) {
	if _, ok := allowedCLIEngines[engine]; !ok {
		return "", fmt.Errorf("unsupported CLI engine %q for provider %q", engine, provider)
	}
	if c != nil && c.BinaryResolver != nil {
		binPath, err := c.BinaryResolver(engine)
		if err != nil {
			return "", fmt.Errorf("%s CLI not found in PATH: VoidWaifu executes %s requests exclusively via %s (%w)", engine, provider, engine, err)
		}
		if strings.TrimSpace(binPath) == "" {
			return "", fmt.Errorf("%s CLI not found in PATH: VoidWaifu executes %s requests exclusively via %s", engine, provider, engine)
		}
		return binPath, nil
	}
	binPath, err := exec.LookPath(engine)
	if err != nil {
		return "", fmt.Errorf("%s CLI not found in PATH: VoidWaifu executes %s requests exclusively via %s", engine, provider, engine)
	}
	return binPath, nil
}

// Generate executes a chat completion request exclusively via the provider's mapped CLI engine.
func (c *Client) Generate(ctx context.Context, req GenerateRequest, onDelta func(StreamDelta)) (*GenerateResult, error) {
	if c == nil {
		return nil, errors.New("llm client is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	provider := NormalizeProvider(req.Provider)
	engine := ResolveCLIEngine(provider)

	reqCopy := req
	reqCopy.Provider = provider

	start := time.Now()
	res, err := c.generateViaCLI(ctx, engine, reqCopy, onDelta)
	if err != nil {
		return nil, err
	}

	res.DurationMs = time.Since(start).Milliseconds()
	res.RoutedVia = engine
	if res.Model == "" {
		res.Model = reqCopy.Model
	}
	if res.Usage.TotalTokens == 0 && (res.Usage.PromptTokens > 0 || res.Usage.CompletionTokens > 0) {
		res.Usage.TotalTokens = res.Usage.PromptTokens + res.Usage.CompletionTokens
	}
	return res, nil
}

// ListModels returns curated models for the provider's backing CLI engine after verifying binary availability.
func (c *Client) ListModels(ctx context.Context, provider, _ string, _ string) ([]ModelInfo, error) {
	if c == nil {
		return nil, errors.New("llm client is not initialized")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	norm := NormalizeProvider(provider)
	engine := ResolveCLIEngine(norm)
	if _, err := c.resolveEngineBinary(engine, norm); err != nil {
		return nil, err
	}
	return curatedModelsForEngine(engine, norm), nil
}
