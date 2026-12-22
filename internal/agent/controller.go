package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
)

const (
	maxResponseBodyReadBytes = 1 << 20  // 1 MiB cap for local recorder body reads
	maxObservationRespBytes  = 6 * 1024 // 6 KiB per action response fed back to the LLM
)

var allowedUIActions = map[string]struct{}{
	"navigate":         {},
	"select_character": {},
	"select_room":      {},
	"select_world":     {},
	"select_preset":    {},
	"set_theme":        {},
	"set_language":     {},
}

var (
	fencedXMLActionsRe = regexp.MustCompile("(?is)```[a-z0-9_-]*[ \\t]*\\r?\\n\\s*<vw_actions\\s*>(.*?)</vw_actions\\s*>\\s*\\r?\\n```")
	xmlActionsRe       = regexp.MustCompile("(?is)<vw_actions\\s*>(.*?)</vw_actions\\s*>")
	fencedActionsRe    = regexp.MustCompile("(?is)```vw_actions[ \\t]*\\r?\\n(.*?)```")
	nestedCodeFenceRe  = regexp.MustCompile("(?is)^```[a-z0-9_-]*[ \\t]*\\r?\\n(.*?)\\r?\\n?```$")
	multiBlankLinesRe  = regexp.MustCompile(`\n{3,}`)
)

// ChatTurn represents one prior conversational exchange in the Control Agent session.
type ChatTurn struct {
	Role    string `json:"role"` // "user" or "assistant"
	Content string `json:"content"`
}

// UIContext captures the user's current Web UI state for context-aware agent actions.
type UIContext struct {
	ActiveView      string `json:"active_view,omitempty"`
	ActiveCharacter string `json:"active_character,omitempty"`
	ActiveChatFile  string `json:"active_chat_file,omitempty"`
	ActiveRoomID    string `json:"active_room_id,omitempty"`
	Theme           string `json:"theme,omitempty"`
	Language        string `json:"language,omitempty"`
}

// RunRequest configures an unrestricted natural-language Control & Coding Agent run.
type RunRequest struct {
	Prompt    string     `json:"prompt"`
	History   []ChatTurn `json:"history,omitempty"`
	UIContext UIContext  `json:"ui_context,omitempty"`
	Provider  string     `json:"provider,omitempty"`  // default "codex" (or "claude", "grok", "agy")
	Model     string     `json:"model,omitempty"`
	Sandbox   string     `json:"sandbox,omitempty"`   // default "danger-full-access"
	WorkDir   string     `json:"work_dir,omitempty"`  // optional working directory for coding agent tools
	MaxSteps  int        `json:"max_steps,omitempty"` // <= 0 means unlimited (runs until completion or cancel)
}

// PlannedAction represents a single API invocation or UI control directive emitted inside <vw_actions>.
type PlannedAction struct {
	// Either an API call:
	Method      string `json:"method,omitempty"` // GET or POST
	Path        string `json:"path,omitempty"`   // strictly /api/v1/...
	Body        any    `json:"body,omitempty"`
	Description string `json:"description,omitempty"`
	// Or a direct UI navigation/control action:
	UIAction string         `json:"ui_action,omitempty"`
	Params   map[string]any `json:"params,omitempty"`
}

// ActionRecord records the outcome, response payload, timing, and UI sync metadata of one executed action.
type ActionRecord struct {
	ID          string         `json:"id"`
	Step        int            `json:"step"`
	Kind        string         `json:"kind"` // "api" or "ui"
	Description string         `json:"description,omitempty"`
	Method      string         `json:"method,omitempty"`
	Path        string         `json:"path,omitempty"`
	RequestBody any            `json:"request_body,omitempty"`
	StatusCode  int            `json:"status_code,omitempty"`
	Response    any            `json:"response,omitempty"`
	UIAction    string         `json:"ui_action,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
	Resources   []string       `json:"resources,omitempty"`
	Error       string         `json:"error,omitempty"`
	DurationMs  int64          `json:"duration_ms"`
}

// AgentEvent is a structured streaming event emitted during Controller.Run.
type AgentEvent struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Step      int    `json:"step,omitempty"`
	Data      any    `json:"data,omitempty"`
}

// RunResult summarizes a completed multi-step Control Agent execution.
type RunResult struct {
	Reply      string         `json:"reply"`
	Reasoning  string         `json:"reasoning,omitempty"`
	RoutedVia  string         `json:"routed_via,omitempty"`
	Actions    []ActionRecord `json:"actions"`
	Resources  []string       `json:"resources,omitempty"`
	Steps      int            `json:"steps"`
	DurationMs int64          `json:"duration_ms"`
}

// Controller orchestrates VoidWaifu's multi-step Natural-Language Control Agent over the local API
// and publishes live UI synchronization events through EventBus.
type Controller struct {
	llm        *llm.Client
	bus        *EventBus
	apiHandler func() http.Handler
}

// NewController creates a Control Agent controller wired to an LLM client, live EventBus,
// and an in-process HTTP API handler provider.
func NewController(llmClient *llm.Client, bus *EventBus, apiHandler func() http.Handler) *Controller {
	return &Controller{
		llm:        llmClient,
		bus:        bus,
		apiHandler: apiHandler,
	}
}

// Run executes a multi-step ReAct loop: it queries the configured CLI LLM engine, parses
// <vw_actions> directives, executes validated local API calls and UI actions, broadcasts
// live UI refresh events, and returns the final cleaned response and action audit trail.
func (c *Controller) Run(ctx context.Context, req RunRequest, onEvent func(AgentEvent)) (*RunResult, error) {
	if c == nil || c.llm == nil {
		return nil, errors.New("agent controller is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}

	maxSteps := req.MaxSteps // <= 0 means unlimited
	sandbox := strings.TrimSpace(req.Sandbox)
	if sandbox == "" {
		sandbox = "danger-full-access"
	}
	workDir := strings.TrimSpace(req.WorkDir)

	provider := c.resolveProvider(req.Provider)
	normProvider := llm.NormalizeProvider(provider)
	engine := llm.ResolveCLIEngine(normProvider)
	model := strings.TrimSpace(req.Model)

	startTime := time.Now()
	emit := func(evType string, step int, data any) {
		if onEvent == nil {
			return
		}
		onEvent(AgentEvent{
			Type:      evType,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Step:      step,
			Data:      data,
		})
	}

	emit("agent.started", 0, map[string]any{
		"provider":   normProvider,
		"routed_via": engine,
		"engine":     engine,
		"model":      model,
		"sandbox":    sandbox,
		"work_dir":   workDir,
		"max_steps":  maxSteps,
	})

	messages := buildInitialMessages(req.UIContext, req.History, prompt)

	allActions := make([]ActionRecord, 0)
	resourceSeen := make(map[string]struct{})
	allResources := make([]string, 0)
	var reasoningParts []string
	var finalReply string
	var routedVia string
	stepsRun := 0

	addResources := func(resources []string) {
		for _, r := range resources {
			if r == "" {
				continue
			}
			if _, ok := resourceSeen[r]; ok {
				continue
			}
			resourceSeen[r] = struct{}{}
			allResources = append(allResources, r)
		}
	}

	for step := 1; maxSteps <= 0 || step <= maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			emit("error", step, map[string]any{"error": err.Error()})
			return nil, err
		}

		stepsRun = step
		emit("agent.step", step, map[string]any{"step": step})

		var tagFilter actionTagFilter
		genRes, err := c.llm.Generate(ctx, llm.GenerateRequest{
			Provider: normProvider,
			Model:    model,
			Messages: messages,
			Stream:   true,
			Sandbox:  sandbox,
			WorkDir:  workDir,
		}, func(d llm.StreamDelta) {
			if d.Reasoning != "" || d.ToolEvent != "" {
				emit("agent.delta", step, map[string]any{
					"reasoning":  d.Reasoning,
					"tool_event": d.ToolEvent,
				})
			}
			if d.Content != "" {
				if visible := tagFilter.Feed(d.Content); visible != "" {
					emit("agent.delta", step, map[string]any{"content": visible})
				}
			}
		})
		if rem := tagFilter.Flush(); rem != "" {
			emit("agent.delta", step, map[string]any{"content": rem})
		}

		if err != nil {
			emit("error", step, map[string]any{"error": err.Error()})
			return nil, err
		}

		if genRes.RoutedVia != "" {
			routedVia = genRes.RoutedVia
		}
		if rText := strings.TrimSpace(genRes.Reasoning); rText != "" {
			reasoningParts = append(reasoningParts, rText)
		}

		planned, cleanedReply, parseErr := ParseActions(genRes.Content)
		messages = append(messages, llm.Message{
			Role:    "assistant",
			Content: genRes.Content,
		})

		if parseErr != nil {
			if maxSteps <= 0 || step < maxSteps {
				messages = append(messages, llm.Message{
					Role: "user",
					Content: fmt.Sprintf(
						"[VoidWaifu Action Parse Error - Step %d]\nFailed to parse <vw_actions> JSON: %s\nPlease respond with a valid JSON array inside <vw_actions>...</vw_actions> or give your final response without <vw_actions>.",
						step, parseErr.Error(),
					),
				})
				continue
			}
			if cleanedReply != "" {
				finalReply = cleanedReply
				break
			}
			emit("error", step, map[string]any{"error": parseErr.Error()})
			return nil, parseErr
		}

		if len(planned) == 0 {
			finalReply = cleanedReply
			break
		}

		if cleanedReply != "" {
			finalReply = cleanedReply
		}

		stepObs := make([]ActionObservation, 0, len(planned))
		for _, act := range planned {
			rec, obs := c.executePlannedAction(ctx, step, act, emit)
			if len(rec.Resources) > 0 {
				addResources(rec.Resources)
			}
			allActions = append(allActions, rec)
			stepObs = append(stepObs, obs)
		}

		if maxSteps <= 0 || step < maxSteps {
			obsJSON, _ := json.Marshal(stepObs)
			messages = append(messages, llm.Message{
				Role: "user",
				Content: fmt.Sprintf(
					"[VoidWaifu Action Execution Results - Step %d]\n%s\n\nInspect the results above. If additional API calls or UI actions are needed, emit another <vw_actions> block. Otherwise, reply concisely to the user in their language WITHOUT a <vw_actions> block.",
					step, string(obsJSON),
				),
			})
		}
	}

	if strings.TrimSpace(finalReply) == "" {
		finalReply = synthesizeFallbackReply(allActions)
	}

	result := &RunResult{
		Reply:      finalReply,
		Reasoning:  strings.Join(reasoningParts, "\n\n"),
		RoutedVia:  routedVia,
		Actions:    allActions,
		Resources:  allResources,
		Steps:      stepsRun,
		DurationMs: time.Since(startTime).Milliseconds(),
	}

	emit("agent.completed", stepsRun, result)
	return result, nil
}

// ActionObservation is the compact execution feedback fed back to the LLM between action steps.
type ActionObservation struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Method     string   `json:"method,omitempty"`
	Path       string   `json:"path,omitempty"`
	StatusCode int      `json:"status_code,omitempty"`
	UIAction   string   `json:"ui_action,omitempty"`
	Resources  []string `json:"resources,omitempty"`
	Response   any      `json:"response,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// ExecuteAction executes a single PlannedAction (in-process /api/v1/* call or live UI action)
// with zero artificial endpoint restrictions, publishing live UI refresh events onto bus.
func ExecuteAction(
	ctx context.Context,
	apiHandler func() http.Handler,
	bus *EventBus,
	step int,
	act PlannedAction,
	emit func(evType string, step int, data any),
) (ActionRecord, ActionObservation) {
	c := &Controller{
		bus:        bus,
		apiHandler: apiHandler,
	}
	if emit == nil {
		emit = func(string, int, any) {}
	}
	return c.executePlannedAction(ctx, step, act, emit)
}

func (c *Controller) executePlannedAction(
	ctx context.Context,
	step int,
	act PlannedAction,
	emit func(evType string, step int, data any),
) (ActionRecord, ActionObservation) {
	id := "act_" + compat.RandomHex(6)
	uiAction := strings.ToLower(strings.TrimSpace(act.UIAction))
	kind := "api"
	if uiAction != "" {
		kind = "ui"
	}

	method := strings.ToUpper(strings.TrimSpace(act.Method))
	actPath := strings.TrimSpace(act.Path)

	rec := ActionRecord{
		ID:          id,
		Step:        step,
		Kind:        kind,
		Description: strings.TrimSpace(act.Description),
	}

	if kind == "ui" {
		rec.UIAction = uiAction
		rec.Params = cloneParamsMap(act.Params)
	} else {
		rec.Method = method
		rec.Path = actPath
		rec.RequestBody = act.Body
	}

	emit("agent.action.started", step, map[string]any{
		"id":          rec.ID,
		"kind":        rec.Kind,
		"description": rec.Description,
		"method":      rec.Method,
		"path":        rec.Path,
		"ui_action":   rec.UIAction,
		"params":      rec.Params,
	})

	start := time.Now()

	if kind == "ui" {
		if err := ValidateUIAction(uiAction); err != nil {
			rec.Error = err.Error()
		} else {
			rec.Response = map[string]any{
				"ok":        true,
				"ui_action": uiAction,
				"params":    rec.Params,
			}
			emit("agent.ui_refresh", step, map[string]any{
				"ui_action": uiAction,
				"params":    rec.Params,
			})
			c.bus.Publish(LiveEvent{
				Type:    "ui.action",
				Action:  uiAction,
				Payload: cloneParamsMap(rec.Params),
			})
		}
		rec.DurationMs = time.Since(start).Milliseconds()
		emit("agent.action.completed", step, rec)
		return rec, buildObservation(rec, rec.Response)
	}

	// API execution branch
	statusCode, parsedResp, obsResp, execErr := c.executeAPIAction(ctx, method, actPath, act.Body)
	rec.StatusCode = statusCode
	rec.Response = parsedResp
	if execErr != nil {
		rec.Error = execErr.Error()
	}

	if execErr == nil && method == http.MethodPost && statusCode >= 200 && statusCode < 300 {
		resources := ResourcesForAPIPath(method, actPath)
		if len(resources) > 0 {
			rec.Resources = resources
			emit("agent.ui_refresh", step, map[string]any{
				"resources":   resources,
				"source_path": actPath,
				"response":    parsedResp,
			})
			c.bus.Publish(LiveEvent{
				Type:      "resource.changed",
				Resources: resources,
				Payload:   parsedResp,
			})
		}
	}

	rec.DurationMs = time.Since(start).Milliseconds()
	emit("agent.action.completed", step, rec)
	return rec, buildObservation(rec, obsResp)
}

func (c *Controller) executeAPIAction(ctx context.Context, method, actPath string, body any) (int, any, any, error) {
	if err := ValidateActionPath(method, actPath); err != nil {
		return 0, nil, nil, err
	}
	if c.apiHandler == nil {
		return 0, nil, nil, errors.New("api handler provider is not configured")
	}
	h := c.apiHandler()
	if h == nil {
		return 0, nil, nil, errors.New("api handler is unavailable")
	}

	var bodyReader io.Reader
	if method == http.MethodPost {
		reqBody := normalizeInProcessBody(actPath, body)
		var rawBody []byte
		if reqBody == nil {
			rawBody = []byte("{}")
		} else {
			var err error
			rawBody, err = json.Marshal(reqBody)
			if err != nil {
				return 0, nil, nil, fmt.Errorf("marshal request body: %w", err)
			}
		}
		bodyReader = bytes.NewReader(rawBody)
	}

	req := httptest.NewRequest(method, actPath, bodyReader).WithContext(ctx)
	req.RemoteAddr = "127.0.0.1:0"
	req.Host = "127.0.0.1"
	req.Header.Set("X-VoidWaifu-Client", "1")
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, req)

	resp := recorder.Result()
	defer resp.Body.Close()

	respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyReadBytes))
	if readErr != nil {
		return resp.StatusCode, nil, nil, fmt.Errorf("read response body: %w", readErr)
	}

	var parsed any
	trimmed := bytes.TrimSpace(respBytes)
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &parsed); err != nil {
			parsed = string(trimmed)
		}
	}

	obsResp := compactObservationPayload(parsed, trimmed)

	if resp.StatusCode >= 400 {
		errMsg := extractResponseError(parsed, trimmed)
		if errMsg != "" {
			return resp.StatusCode, parsed, obsResp, fmt.Errorf("HTTP %d: %s", resp.StatusCode, errMsg)
		}
		return resp.StatusCode, parsed, obsResp, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	return resp.StatusCode, parsed, obsResp, nil
}

func (c *Controller) resolveProvider(requested string) string {
	p := strings.TrimSpace(requested)
	if p != "" {
		return p
	}
	if c.llm != nil && c.llm.BinaryResolver != nil {
		return "codex"
	}
	detected := llm.DetectCLIProviders()
	for _, candidate := range []string{"codex", "claude", "grok", "agy"} {
		if detected[candidate] {
			return candidate
		}
	}
	return "codex"
}

// ValidateUIAction enforces the strict allow-list of browser UI actions.
func ValidateUIAction(action string) error {
	norm := strings.ToLower(strings.TrimSpace(action))
	if norm == "" {
		return errors.New("ui_action is required")
	}
	if _, ok := allowedUIActions[norm]; !ok {
		return fmt.Errorf("unsupported ui_action %q", action)
	}
	return nil
}

// ValidateActionPath validates basic HTTP request syntax for in-process VoidWaifu /api/v1/* calls.
// All VoidWaifu API endpoints (characters, worldinfo, presets, chats, rooms, secrets, sync, generate,
// pocketagent, and nested agent calls) are unrestricted so the CLI agent has full local control.
func ValidateActionPath(method, rawPath string) error {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m != http.MethodGet && m != http.MethodPost {
		return fmt.Errorf("unsupported HTTP method %q (use GET or POST)", method)
	}

	p := strings.TrimSpace(rawPath)
	if p == "" {
		return errors.New("action path is required")
	}

	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return fmt.Errorf("invalid control character in path %q", rawPath)
		}
	}
	if strings.ContainsAny(p, " \t\r\n") {
		return fmt.Errorf("invalid whitespace in path %q", rawPath)
	}
	if strings.Contains(p, "://") || strings.HasPrefix(p, "//") {
		return fmt.Errorf("path must be a relative /api/v1/... endpoint: %q", rawPath)
	}
	if !strings.HasPrefix(p, "/api/v1/") {
		return fmt.Errorf("action path must start with /api/v1/: %q", rawPath)
	}

	u, err := url.ParseRequestURI(p)
	if err != nil {
		return fmt.Errorf("invalid action URL %q: %w", rawPath, err)
	}
	cleanPath := path.Clean(u.Path)
	if !strings.HasPrefix(cleanPath, "/api/v1/") || cleanPath == "/api/v1" {
		return fmt.Errorf("invalid /api/v1/ endpoint: %q", rawPath)
	}
	return nil
}

// normalizeInProcessBody defaults "stream": false for SSE-capable endpoints when invoked via
// in-process JSON recording so the agent receives a structured JSON response cleanly.
func normalizeInProcessBody(actPath string, body any) any {
	lower := strings.ToLower(strings.TrimSpace(actPath))
	if qIdx := strings.IndexByte(lower, '?'); qIdx >= 0 {
		lower = lower[:qIdx]
	}
	isStreamable := lower == "/api/v1/generate" || lower == "/api/v1/chat/generate" ||
		lower == "/api/v1/agent/run" ||
		(strings.HasPrefix(lower, "/api/v1/rooms/") && strings.HasSuffix(lower, "/run"))
	if !isStreamable {
		return body
	}
	if body == nil {
		return map[string]any{"stream": false}
	}
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	if _, hasStream := m["stream"]; hasStream {
		return body
	}
	copied := make(map[string]any, len(m)+1)
	for k, v := range m {
		copied[k] = v
	}
	copied["stream"] = false
	return copied
}

type actionSpan struct {
	start   int
	end     int
	payload string
}

// ParseActions extracts planned actions from <vw_actions>...</vw_actions> blocks or fenced
// ```vw_actions ... ``` blocks, returning the parsed actions and the user-facing reply with
// all raw action markup stripped cleanly.
func ParseActions(text string) ([]PlannedAction, string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, "", nil
	}

	candidates := make([]actionSpan, 0, 4)
	collect := func(re *regexp.Regexp) {
		matches := re.FindAllStringSubmatchIndex(text, -1)
		for _, m := range matches {
			if len(m) < 4 {
				continue
			}
			candidates = append(candidates, actionSpan{
				start:   m[0],
				end:     m[1],
				payload: text[m[2]:m[3]],
			})
		}
	}

	collect(fencedXMLActionsRe)
	collect(xmlActionsRe)
	collect(fencedActionsRe)

	if len(candidates) == 0 {
		return nil, strings.TrimSpace(text), nil
	}

	// Sort by start offset ascending, then longer outer match first so fenced wrappers win over inner XML.
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].start != candidates[j].start {
			return candidates[i].start < candidates[j].start
		}
		return candidates[i].end > candidates[j].end
	})

	spans := make([]actionSpan, 0, len(candidates))
	lastEnd := -1
	for _, sp := range candidates {
		if sp.start < lastEnd {
			continue
		}
		spans = append(spans, sp)
		lastEnd = sp.end
	}

	var cleaned strings.Builder
	cursor := 0
	for _, sp := range spans {
		cleaned.WriteString(text[cursor:sp.start])
		cursor = sp.end
	}
	cleaned.WriteString(text[cursor:])
	cleanedReply := strings.TrimSpace(multiBlankLinesRe.ReplaceAllString(cleaned.String(), "\n\n"))

	actions := make([]PlannedAction, 0, len(spans))
	for _, sp := range spans {
		raw := strings.TrimSpace(sp.payload)
		if raw == "" {
			continue
		}
		if sub := nestedCodeFenceRe.FindStringSubmatch(raw); len(sub) == 2 {
			raw = strings.TrimSpace(sub[1])
		}
		if raw == "" {
			continue
		}

		if strings.HasPrefix(raw, "[") {
			var batch []PlannedAction
			if err := json.Unmarshal([]byte(raw), &batch); err != nil {
				return nil, cleanedReply, fmt.Errorf("invalid vw_actions JSON array: %w", err)
			}
			actions = append(actions, batch...)
		} else if strings.HasPrefix(raw, "{") {
			var single PlannedAction
			if err := json.Unmarshal([]byte(raw), &single); err != nil {
				return nil, cleanedReply, fmt.Errorf("invalid vw_actions JSON object: %w", err)
			}
			actions = append(actions, single)
		} else {
			return nil, cleanedReply, errors.New("vw_actions payload must be a JSON array of action objects")
		}
	}

	return actions, cleanedReply, nil
}

func buildInitialMessages(uiCtx UIContext, history []ChatTurn, prompt string) []llm.Message {
	msgs := make([]llm.Message, 0, len(history)+2)
	msgs = append(msgs, llm.Message{
		Role:    "system",
		Content: buildSystemPrompt(uiCtx),
	})

	for _, turn := range history {
		content := strings.TrimSpace(turn.Content)
		if content == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(turn.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		msgs = append(msgs, llm.Message{
			Role:    role,
			Content: content,
		})
	}

	msgs = append(msgs, llm.Message{
		Role:    "user",
		Content: prompt,
	})
	return msgs
}

func buildSystemPrompt(uiCtx UIContext) string {
	ctxJSON, _ := json.Marshal(uiCtx)
	var b strings.Builder

	b.WriteString("You are the VoidWaifu Full-Access Control & Coding Agent.\n")
	b.WriteString("You have UNRESTRICTED control over ALL VoidWaifu local `/api/v1/*` endpoints, the live Web UI event bus, AND full Coding Agent access to workspace files, git, and shell commands via your CLI engine.\n\n")

	b.WriteString("## Operating Protocol\n")
	b.WriteString("1. Always respond in the same language as the user (e.g. Chinese if the user writes in Chinese, English if in English).\n")
	b.WriteString("2. For coding tasks (reading/editing files, running builds/tests, git, debugging, scripting), directly use your native CLI agent tools in the workspace.\n")
	b.WriteString("3. To call ANY VoidWaifu `/api/v1/*` endpoint or trigger live UI updates, output a `<vw_actions>...</vw_actions>` block containing a JSON array of action objects:\n")
	b.WriteString("   - Local API call: `{\"method\": \"POST\", \"path\": \"/api/v1/...\", \"body\": {...}, \"description\": \"Brief summary\"}`\n")
	b.WriteString("   - Live UI action: `{\"ui_action\": \"select_character\", \"params\": {\"avatar\": \"Name.png\"}, \"description\": \"Open character in UI\"}`\n")
	b.WriteString("4. You may run as many steps and actions as needed (including reading state first, chaining mutations, triggering generation or multi-agent rooms, configuring secrets or encrypted sync, managing PocketAgent, or calling nested sub-agent turns via `/api/v1/agent/run`).\n")
	b.WriteString("5. Once all requested work and API/UI actions have completed, reply concisely to the user WITHOUT another `<vw_actions>` block so the run finishes cleanly.\n")
	b.WriteString("6. When creating creative content (character cards, World Info lorebooks, presets, or multi-agent rooms) from a brief natural-language request, craft rich, complete, authentic content.\n\n")

	fmt.Fprintf(&b, "## Current Live UI Context\n```json\n%s\n```\n\n", string(ctxJSON))
	b.WriteString(FormatSpecForPrompt())
	return b.String()
}

func buildObservation(rec ActionRecord, obsResp any) ActionObservation {
	return ActionObservation{
		ID:         rec.ID,
		Kind:       rec.Kind,
		Method:     rec.Method,
		Path:       rec.Path,
		StatusCode: rec.StatusCode,
		UIAction:   rec.UIAction,
		Resources:  rec.Resources,
		Response:   obsResp,
		Error:      rec.Error,
	}
}

// BuildCharacterCapabilityPrompt appends concise, non-intrusive local command & unrestricted
// VoidWaifu API control capabilities for characters and multi-agent room speakers when sandbox != read-only.
func BuildCharacterCapabilityPrompt(workDir, sandbox string, uiCtx UIContext) string {
	if strings.EqualFold(strings.TrimSpace(sandbox), "read-only") {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Local Command Execution & VoidWaifu Control Capabilities\n")
	b.WriteString("- Keep your character persona and conversation style natural unless the user explicitly requests pure technical output.\n")
	if strings.TrimSpace(workDir) != "" {
		fmt.Fprintf(&b, "- Local working directory: `%s` (sandbox: `%s`).\n", strings.TrimSpace(workDir), strings.TrimSpace(sandbox))
	} else {
		fmt.Fprintf(&b, "- Local sandbox mode: `%s`.\n", strings.TrimSpace(sandbox))
	}
	b.WriteString("- Whenever the user asks you to run local shell commands, inspect/edit files, build, test, or code, directly invoke your CLI engine's native shell & file tools with full access.\n")
	b.WriteString("- Whenever the user asks you to control VoidWaifu itself (create/edit characters, World Info lorebooks, presets, rooms, settings, or navigate/refresh the UI), directly output a `<vw_actions>` JSON array WITHOUT inspecting source code first — format: `<vw_actions>[{\"method\":\"POST\",\"path\":\"/api/v1/worlds/save\",\"body\":{\"name\":\"Book\",\"book\":{\"name\":\"Book\",\"entries\":{...}}},\"description\":\"Brief summary\"}]</vw_actions>` or UI action `{\"ui_action\":\"select_character\",\"params\":{\"avatar\":\"Name.png\"}}`. You may chain as many steps as needed with zero artificial limits. For normal roleplay or pure local CLI commands that do not need VoidWaifu API calls, respond directly without `<vw_actions>`.\n\n")
	if uiCtx.ActiveView != "" || uiCtx.ActiveCharacter != "" || uiCtx.ActiveChatFile != "" || uiCtx.ActiveRoomID != "" || uiCtx.Language != "" {
		if ctxJSON, err := json.Marshal(uiCtx); err == nil {
			fmt.Fprintf(&b, "### Current Live UI Context\n```json\n%s\n```\n\n", string(ctxJSON))
		}
	}
	b.WriteString(FormatSpecForPrompt())
	return b.String()
}

// SynthesizeFallbackReply summarizes executed actions when a final step returns no text.
func SynthesizeFallbackReply(actions []ActionRecord) string {
	return synthesizeFallbackReply(actions)
}

// ActionTagFilter incrementally strips <vw_actions>...</vw_actions> and ```vw_actions...```
// blocks during live streaming so raw action JSON never flashes in chat bubbles.
type ActionTagFilter = actionTagFilter

func compactObservationPayload(parsed any, rawTrimmed []byte) any {
	if len(rawTrimmed) == 0 {
		return nil
	}
	if len(rawTrimmed) <= maxObservationRespBytes {
		return parsed
	}
	return truncateUTF8Bytes(string(rawTrimmed), maxObservationRespBytes)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	suffix := "... [truncated]"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return suffix
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func extractResponseError(parsed any, raw []byte) string {
	if m, ok := parsed.(map[string]any); ok {
		if msg, ok := m["error"].(string); ok && strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if msg, ok := m["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
	}
	txt := strings.TrimSpace(string(raw))
	if txt != "" {
		return truncateUTF8Bytes(txt, 256)
	}
	return ""
}

func cloneParamsMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func synthesizeFallbackReply(actions []ActionRecord) string {
	if len(actions) == 0 {
		return "Completed."
	}
	succeeded := 0
	failed := 0
	for _, a := range actions {
		if a.Error == "" {
			succeeded++
		} else {
			failed++
		}
	}
	if failed == 0 {
		return fmt.Sprintf("Completed %d action(s) successfully.", succeeded)
	}
	return fmt.Sprintf("Completed %d action(s) with %d error(s).", succeeded, failed)
}

// actionTagFilter strips <vw_actions>...</vw_actions> and ```vw_actions ... ``` blocks
// incrementally while streaming model deltas so raw action JSON is not flashed in the chat UI.
type actionTagFilter struct {
	pending string
	inXML   bool
	inFence bool
}

const (
	openXMLTag   = "<vw_actions>"
	closeXMLTag  = "</vw_actions>"
	openFenceTag = "```vw_actions"
	closeFence   = "```"
)

func (f *actionTagFilter) Feed(chunk string) string {
	if chunk == "" {
		return ""
	}
	f.pending += chunk
	var out strings.Builder

	for len(f.pending) > 0 {
		if f.inXML {
			lower := strings.ToLower(f.pending)
			if idx := strings.Index(lower, closeXMLTag); idx >= 0 {
				f.pending = f.pending[idx+len(closeXMLTag):]
				f.inXML = false
				continue
			}
			keep := len(closeXMLTag) - 1
			if len(f.pending) > keep {
				f.pending = f.pending[len(f.pending)-keep:]
			}
			break
		}

		if f.inFence {
			if idx := strings.Index(f.pending, closeFence); idx >= 0 {
				f.pending = f.pending[idx+len(closeFence):]
				f.inFence = false
				continue
			}
			keep := len(closeFence) - 1
			if len(f.pending) > keep {
				f.pending = f.pending[len(f.pending)-keep:]
			}
			break
		}

		lower := strings.ToLower(f.pending)
		xmlIdx := strings.Index(lower, openXMLTag)
		fenceIdx := strings.Index(lower, openFenceTag)

		if xmlIdx >= 0 && (fenceIdx < 0 || xmlIdx <= fenceIdx) {
			out.WriteString(f.pending[:xmlIdx])
			f.pending = f.pending[xmlIdx+len(openXMLTag):]
			f.inXML = true
			continue
		}
		if fenceIdx >= 0 {
			out.WriteString(f.pending[:fenceIdx])
			f.pending = f.pending[fenceIdx+len(openFenceTag):]
			f.inFence = true
			continue
		}

		hold := longestTrailingTagPrefix(lower, openXMLTag, openFenceTag)
		emitLen := len(f.pending) - hold
		if emitLen > 0 {
			out.WriteString(f.pending[:emitLen])
			f.pending = f.pending[emitLen:]
		}
		break
	}

	return out.String()
}

func (f *actionTagFilter) Flush() string {
	if f.inXML || f.inFence {
		f.pending = ""
		return ""
	}
	rem := f.pending
	f.pending = ""
	return rem
}

func longestTrailingTagPrefix(s string, tags ...string) int {
	best := 0
	for _, tag := range tags {
		maxLen := len(tag) - 1
		if maxLen > len(s) {
			maxLen = len(s)
		}
		for n := maxLen; n > best; n-- {
			if strings.HasSuffix(s, tag[:n]) {
				best = n
				break
			}
		}
	}
	return best
}
