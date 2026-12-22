package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
)

type stCompletion struct {
	Messages          []json.RawMessage
	Contents          []json.RawMessage
	SystemInstruction json.RawMessage
	Model             string
	Source            string `json:"chat_completion_source"`
	Custom            string `json:"custom_url"`
	Proxy             string `json:"reverse_proxy"`
	Stream            *bool
	Temperature       *float64
	TopP              *float64 `json:"top_p"`
	Frequency         *float64 `json:"frequency_penalty"`
	Presence          *float64 `json:"presence_penalty"`
	MaxTokens         int      `json:"max_tokens"`
	MaxCompletion     int      `json:"max_completion_tokens"`
	Stop              any
	Effort            string `json:"reasoning_effort"`
	Tools             []json.RawMessage
	Choice            any `json:"tool_choice"`
	Type              string
	Provider          string           `json:"voidwaifu_provider"`
	Base              string           `json:"voidwaifu_base_url"`
	Sandbox           string           `json:"voidwaifu_sandbox"`
	WorkDir           string           `json:"voidwaifu_work_dir"`
	Reasoning         string           `json:"voidwaifu_reasoning_effort"`
	Character         string           `json:"voidwaifu_character"`
	ChatFile          string           `json:"voidwaifu_chat_file"`
	Preset            string           `json:"voidwaifu_preset"`
	Actions           bool             `json:"voidwaifu_enable_actions"`
	UI                *agent.UIContext `json:"voidwaifu_ui_context"`
}

func stMessages(in stCompletion) ([]llm.Message, error) {
	raw := in.Messages
	google := len(raw) == 0
	if google {
		raw = in.Contents
		if len(in.SystemInstruction) > 0 {
			raw = append([]json.RawMessage{in.SystemInstruction}, raw...)
		}
	}
	var out []llm.Message
	for i, b := range raw {
		var m struct {
			llm.Message
			Content any `json:"content"`
			Parts   []any
			Call    *llm.ToolFunctionCall `json:"function_call"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		if google {
			m.Content = m.Parts
			if i == 0 && len(in.SystemInstruction) > 0 {
				m.Role = "system"
			}
			if m.Role == "model" {
				m.Role = "assistant"
			}
		}
		switch v := m.Content.(type) {
		case string:
			m.Message.Content = v
		case []any:
			var parts []string
			var cParts []llm.ContentPart
			for _, p := range v {
				obj, ok := p.(map[string]any)
				if !ok {
					continue
				}
				if t, ok := obj["text"].(string); ok {
					parts = append(parts, t)
					cParts = append(cParts, llm.ContentPart{Type: "text", Text: t})
					continue
				}
				pType, _ := obj["type"].(string)
				if pType == "image_url" {
					switch iv := obj["image_url"].(type) {
					case string:
						if strings.TrimSpace(iv) != "" {
							cParts = append(cParts, llm.ContentPart{Type: "image_url", ImageURL: strings.TrimSpace(iv)})
						}
					case map[string]any:
						if u, _ := iv["url"].(string); strings.TrimSpace(u) != "" {
							cParts = append(cParts, llm.ContentPart{Type: "image_url", ImageURL: strings.TrimSpace(u)})
						}
					}
				} else if inline, ok := obj["inlineData"].(map[string]any); ok {
					mime, _ := inline["mimeType"].(string)
					data, _ := inline["data"].(string)
					if mime != "" && data != "" {
						cParts = append(cParts, llm.ContentPart{
							Type:     "image_url",
							ImageURL: "data:" + mime + ";base64," + data,
						})
					}
				}
			}
			m.Message.Content = strings.Join(parts, "\n")
			if len(cParts) > 0 {
				m.Message.ContentParts = cParts
			}
		}
		if m.Call != nil {
			m.ToolCalls = append(m.ToolCalls, llm.ToolCall{Type: "function", Function: *m.Call})
		}
		if m.Role != "" {
			out = append(out, m.Message)
		}
	}
	return out, nil
}

func carrierField(f llm.ToolFunctionDef) string {
	props, _ := f.Parameters["properties"].(map[string]any)
	var keys []string
	for k, v := range props {
		if p, ok := v.(map[string]any); ok && p["type"] == "string" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var required []string
	b, _ := json.Marshal(f.Parameters["required"])
	_ = json.Unmarshal(b, &required)
	for _, k := range required {
		if p, ok := props[k].(map[string]any); ok && p["type"] == "string" {
			return k
		}
	}
	for _, k := range []string{"response", "content", "story_text"} {
		if _, ok := props[k]; ok {
			return k
		}
	}
	if len(keys) > 0 {
		return keys[0]
	}
	if f.Name == "transam_content" || f.Name == "output_everything_here" {
		return "content"
	}
	return "response"
}

func chosenToolName(choice map[string]any) string {
	fn, _ := choice["function"].(map[string]any)
	name, _ := fn["name"].(string)
	if name == "" {
		name, _ = choice["name"].(string)
	}
	return name
}

func detectCarrierOutputTool(tools []llm.ToolDefinition, choice any) (string, string) {
	forced := ""
	switch v := choice.(type) {
	case map[string]any:
		forced = chosenToolName(v)
		if forced == "" {
			return "", ""
		}
	case string:
		if v != "auto" && v != "required" && v != "" {
			return "", ""
		}
	case nil:
	default:
		return "", ""
	}
	for _, t := range tools {
		n := t.Function.Name
		if forced != "" && forced != n {
			continue
		}
		switch n {
		case "submit_story_output", "transam_content", "output_everything_here", "submit_output", "submit_response", "output_response", "deliver_response", "return_response":
		default:
			continue
		}
		return n, carrierField(t.Function)
	}
	return "", ""
}

func hasSTArmorSignature(messages []llm.Message) bool {
	for _, m := range messages {
		c := m.Content
		if strings.Contains(c, "[Session-ID:") ||
			strings.Contains(c, "SPECIAL INSTRUCTION: think silently") ||
			strings.Contains(c, "<stream_typesetting_spec>") ||
			strings.Contains(c, "<ta_rule_") ||
			strings.Contains(c, "⟦U:") ||
			strings.Contains(c, "[注音说明:") ||
			strings.Contains(c, "UTF-16 hex codepoint") {
			return true
		}
	}
	return false
}

func (s *Server) compileST(in stCompletion) (llm.GenerateRequest, engine.ExecOptions, error) {
	opts := engine.ExecOptions{
		Provider: strings.TrimSpace(in.Provider), Model: in.Model, BaseURL: in.Base,
		Sandbox: in.Sandbox, WorkDir: in.WorkDir, UIContext: in.UI,
		RawMode: !in.Actions || len(in.Tools) > 0,
	}
	if opts.Provider == "" && in.Source != "" {
		opts.Provider = llm.NormalizeProvider(in.Source)
		if strings.EqualFold(in.Source, "vertexai") {
			opts.Provider = "google"
		}
	}
	preset, _ := s.engine.ResolvePreset(in.Preset)
	provider, base, model, key := s.engine.ResolveConnection(opts, preset)
	if opts.BaseURL == "" && !engine.IsDirectCLIProfile(provider) {
		if in.Custom != "" {
			opts.BaseURL = in.Custom
		} else {
			opts.BaseURL = in.Proxy
		}
		if opts.BaseURL != "" {
			provider, base, model, key = s.engine.ResolveConnection(opts, preset)
		}
	}
	q := llm.GenerateRequest{
		Provider: provider, BaseURL: base, Model: model, APIKey: key,
		Stream: in.Stream != nil && *in.Stream, Temperature: in.Temperature, TopP: in.TopP,
		FrequencyPenalty: in.Frequency, PresencePenalty: in.Presence,
		MaxTokens: in.MaxCompletion, ReasoningEffort: in.Reasoning, ToolChoice: in.Choice,
	}
	q.Sandbox, q.WorkDir = s.engine.ResolveWorkspace(opts)
	if q.MaxTokens <= 0 {
		q.MaxTokens = in.MaxTokens
	}
	if q.ReasoningEffort == "" {
		q.ReasoningEffort = in.Effort
	}
	switch stop := in.Stop.(type) {
	case string:
		q.Stop = []string{stop}
	case []any:
		for _, v := range stop {
			if t, ok := v.(string); ok {
				q.Stop = append(q.Stop, t)
			}
		}
	}
	for _, b := range in.Tools {
		var t llm.ToolDefinition
		if json.Unmarshal(b, &t) != nil {
			continue
		}
		if t.Function.Name == "" {
			_ = json.Unmarshal(b, &t.Function)
		}
		if t.Function.Name != "" {
			q.Tools = append(q.Tools, t)
		}
	}
	q.ResponseToolName, q.ResponseToolField = detectCarrierOutputTool(q.Tools, q.ToolChoice)
	if q.ResponseToolName != "" {
		q.Sandbox = "read-only"
	}
	var err error
	q.Messages, err = stMessages(in)
	if err == nil && len(q.Messages) == 0 {
		err = fmt.Errorf("messages or contents required")
	}
	if err == nil {
		if !in.Actions || len(q.Tools) > 0 || q.ResponseToolName != "" || hasSTArmorSignature(q.Messages) {
			opts.RawMode = true
			q.PassthroughMode = true
		}
	}
	return q, opts, err
}

func jsonEscapeStringBody(text string) string {
	b, _ := json.Marshal(text)
	return string(b[1 : len(b)-1])
}

// Only potential argument objects need complete validation before emission.
type carrierStream struct {
	name, field, id string
	prefix          strings.Builder
	started         bool
	send            func(map[string]any)
}

func (c *carrierStream) push(text string, end bool) {
	if !c.started {
		c.prefix.WriteString(text)
		text = c.prefix.String()
		trimmed := strings.TrimSpace(text)
		if !end && (trimmed == "" || trimmed[0] == '{') {
			return
		}
		c.prefix.Reset()
		key, _ := json.Marshal(c.field)
		args := "{" + string(key) + ":\""
		if end {
			args = carrierArguments(c.field, text)
		}
		c.send(map[string]any{"index": 0, "id": c.id, "type": "function", "function": map[string]string{"name": c.name, "arguments": args}})
		c.started = true
		if end {
			return
		}
	}
	text = jsonEscapeStringBody(text)
	if end {
		text += "\"}"
	}
	if text != "" {
		c.send(map[string]any{"index": 0, "function": map[string]string{"arguments": text}})
	}
}

func requestedFunctions(q llm.GenerateRequest) (map[string]bool, bool) {
	if q.ResponseToolName != "" || q.ToolChoice == "none" {
		return nil, false
	}
	names := make(map[string]bool)
	choice, _ := q.ToolChoice.(map[string]any)
	name := chosenToolName(choice)
	for _, tool := range q.Tools {
		if name == "" || tool.Function.Name == name {
			names[tool.Function.Name] = true
		}
	}
	return names, name != "" || q.ToolChoice == "required" && len(names) > 0
}

func structuredCall(names map[string]bool, text, id string) *llm.ToolCall {
	var call struct {
		Name      string
		Arguments json.RawMessage
	}
	if len(names) == 0 || json.Unmarshal([]byte(text), &call) != nil || !names[call.Name] {
		return nil
	}
	var args map[string]any
	if json.Unmarshal(call.Arguments, &args) != nil || args == nil {
		return nil
	}
	return &llm.ToolCall{ID: id, Type: "function", Function: llm.ToolFunctionCall{Name: call.Name, Arguments: string(call.Arguments)}}
}

func carrierArguments(field, text string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(text), &obj) == nil {
		if _, ok := obj[field].(string); ok {
			return text
		}
	}
	b, _ := json.Marshal(map[string]string{field: text})
	return string(b)
}

func (s *Server) handleSTChatCompletionsGenerate(w http.ResponseWriter, r *http.Request) {
	type object = map[string]any
	started := false
	send := func(data object) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
	}
	done := func() { fmt.Fprint(w, "data: [DONE]\n\n"); _ = http.NewResponseController(w).Flush() }
	fail := func(status int, msg string) {
		body := object{"error": object{"type": "cli_engine_error", "message": msg}}
		if started {
			send(body)
			done()
		} else {
			writeJSON(w, status, body)
		}
	}
	var in stCompletion
	if err := decodeJSONBody(w, r, maxUploadBodyBytes, &in); err != nil {
		fail(400, err.Error())
		return
	}
	if s.engine == nil || s.llmClient == nil {
		fail(503, "CLI engine unavailable")
		return
	}
	q, opts, err := s.compileST(in)
	if err != nil {
		fail(400, err.Error())
		return
	}
	start := time.Now()
	id := "chatcmpl-" + compat.RandomHex(12)
	model := q.Model
	envelope := func(kind string, choices []object) object {
		return object{"object": kind, "id": id, "created": start.Unix(), "model": model, "choices": choices}
	}
	chunk := func(delta, meta object, finish any) {
		data := envelope("chat.completion.chunk", []object{{"index": 0, "delta": delta, "finish_reason": finish}})
		if meta != nil {
			data["voidwaifu"] = meta
		}
		send(data)
	}
	begin := func() {
		if started {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		started = true
		chunk(object{"role": "assistant"}, nil, nil)
	}
	carrier := carrierStream{name: q.ResponseToolName, field: q.ResponseToolField, id: "call_vw_" + compat.RandomHex(10), send: func(call object) { chunk(object{"tool_calls": []object{call}}, nil, nil) }}
	requested, required := requestedFunctions(q)
	visible := false
	emit := func(kind string, data object) {
		if !q.Stream {
			return
		}
		begin()
		switch kind {
		case "action.started", "action.completed":
			chunk(object{}, object{strings.ReplaceAll(kind, ".", "_"): data}, nil)
		case "item.delta":
			if v, _ := data["reasoning"].(string); v != "" {
				chunk(object{"reasoning_content": v}, nil, nil)
			}
			if v, _ := data["tool_event"].(string); v != "" {
				chunk(object{}, object{"tool_event": v}, nil)
			}
			if v, _ := data["content"].(string); v != "" {
				if len(requested) > 0 {
					return
				}
				visible = true
				if carrier.name != "" {
					carrier.push(v, false)
				} else {
					chunk(object{"content": v}, nil, nil)
				}
			}
		}
	}
	res, err := s.engine.GenerateCompiled(r.Context(), s.llmClient, opts, q, emit)
	if err != nil {
		fail(502, err.Error())
		return
	}
	model = res.Model
	meta := object{"duration_ms": time.Since(start).Milliseconds(), "routed_via": res.RoutedVia}
	var call *llm.ToolCall
	if carrier.name == "" && len(res.ToolCalls) > 0 && requested[res.ToolCalls[0].Function.Name] {
		cCopy := res.ToolCalls[0]
		if cCopy.ID == "" {
			cCopy.ID = carrier.id
		}
		if cCopy.Type == "" {
			cCopy.Type = "function"
		}
		call = &cCopy
	}
	if call == nil {
		call = structuredCall(requested, res.Content, carrier.id)
	}
	if required && call == nil {
		fail(502, "Expected a declared function call with a JSON arguments object")
		return
	}
	finish := "stop"
	if carrier.name != "" || call != nil {
		finish = "tool_calls"
	}
	if len(res.Actions) > 0 {
		// Intermediate action steps can include visible progress before the final answer.
		meta["final_content"] = res.Content
		meta["actions"] = res.Actions
	}
	if !q.Stream && len(res.ToolEvents) > 0 {
		meta["tool_events"] = res.ToolEvents
	}
	if q.Stream {
		begin()
		if call != nil {
			chunk(object{"tool_calls": []object{{"index": 0, "id": call.ID, "type": call.Type, "function": call.Function}}}, nil, nil)
		} else if len(requested) > 0 {
			chunk(object{"content": res.Content}, nil, nil)
		} else if !visible && res.Content != "" {
			emit("item.delta", object{"content": res.Content})
		}
		if carrier.name != "" {
			carrier.push("", true)
		}
		chunk(object{}, meta, finish)
		usage := envelope("chat.completion.chunk", []object{})
		usage["usage"] = res.Usage
		send(usage)
		done()
		return
	}
	message := object{"role": "assistant", "content": res.Content}
	if res.Reasoning != "" {
		message["reasoning_content"] = res.Reasoning
	}
	if carrier.name != "" {
		call = &llm.ToolCall{ID: carrier.id, Type: "function", Function: llm.ToolFunctionCall{Name: carrier.name, Arguments: carrierArguments(carrier.field, res.Content)}}
	}
	if call != nil {
		message["content"] = nil
		message["tool_calls"] = []llm.ToolCall{*call}
	}
	body := envelope("chat.completion", []object{{"index": 0, "message": message, "finish_reason": finish}})
	body["usage"] = res.Usage
	body["voidwaifu"] = meta
	writeJSON(w, 200, body)
}
