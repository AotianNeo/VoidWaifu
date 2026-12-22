package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
)

func TestSTCompletionCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX CLI stub")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "codex")
	stub := `#!/bin/sh
cd "${0%/*}"
echo "$@" >> args
cat > input
echo '{"type":"item.completed","item":{"type":"reasoning","text":"thinking"}}'
if grep -q 'Action Execution Results' input; then
 echo '{"type":"item.completed","item":{"type":"agent_message","text":"finished"}}'
else
 cat reply
fi
echo '{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":2}}'
`
	if err := os.WriteFile(binary, []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	client := llm.NewClient("")
	client.BinaryResolver = func(name string) (string, error) {
		if name != "codex" {
			t.Fatal(name)
		}
		return binary, nil
	}
	e := engine.NewEngine(nil, nil, client)
	e.APIHandler = func() http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, true) })
	}
	mux := http.NewServeMux()
	(&Server{engine: e, llmClient: client}).registerSillyTavernCompatRoutes(mux)
	type obj = map[string]any
	weather := obj{"type": "function", "function": obj{"name": "lookup_weather"}}
	const story = "line\n\"quoted\"\\\t\r\x01"
	for _, tc := range []struct {
		name            string
		stream, carrier bool
		choice          any
		text            string
	}{
		{"auto", true, true, "auto", story},
		{"twintail", true, true, "auto", "⟦U:4F60 597D⟧"},
		{"forced", true, true, obj{"function": obj{"name": "submit_story_output"}}, story},
		{"direct", true, true, nil, `{"response":"ready"}`},
		{"json", false, true, nil, story},
		{"jsonDirect", false, true, "required", `{"response":"ready"}`},
		{"invalidNamed", false, false, weather, "ordinary prose"},
		{"weatherAutoCall", true, false, "auto", `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"weatherAutoPlain", false, false, "auto", "ordinary prose"},
		{"weatherOmittedCall", false, false, nil, `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"weatherOmittedPlain", true, false, nil, "ordinary prose"},
		{"weatherNone", true, false, "none", `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"weatherCall", true, false, weather, `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"requiredJSON", false, false, "required", `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"requiredStream", true, false, "required", `{"name":"lookup_weather","arguments":{"city":"Rome"}}`},
		{"invalidText", false, false, "required", "ordinary prose"},
		{"invalidName", true, false, "required", `{"name":"unknown","arguments":{}}`},
		{"plain", false, false, "none", "plain reply"},
		{"actions", true, false, nil, `<vw_actions>[{"method":"GET","path":"/api/v1/health"}]</vw_actions>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply, _ := json.Marshal(obj{"type": "item.completed", "item": obj{"type": "agent_message", "text": tc.text}})
			if err := os.WriteFile(filepath.Join(dir, "reply"), append(reply, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			body := obj{"voidwaifu_provider": "codex", "chat_completion_source": "claude", "custom_url": "https://stale.invalid", "stream": tc.stream, "tool_choice": tc.choice, "voidwaifu_enable_actions": tc.name == "actions" || tc.carrier,
				"messages": json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"part one"},{"type":"image_url"},{"type":"text","text":"part two"}]},{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"read_turn_input","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"real input"}]`)}
			if tc.carrier {
				body["tools"] = json.RawMessage(`[42,{"function":{"name":"read_turn_input"}},{"function":{"name":"submit_story_output","parameters":{"properties":{"response":{"type":"string"}}}}}]`)
			}
			if tc.name == "twintail" {
				// Captured from Twintail v5.0.14 with its default tool choice.
				body["tools"] = json.RawMessage(`[{"type":"function","function":{"name":"submit_story_output","description":"Emit the entire reply inside this tool. Place every part of the answer in the response field and do not write plain assistant text outside this tool call.","parameters":{"type":"object","properties":{"response":{"type":"string","description":"Complete reply text following all requested tags and structure."}},"required":["response"]}}},{"type":"function","function":{"name":"read_turn_input","description":"Internal turn input buffer reader (already resolved for the current turn; do not invoke again).","parameters":{"type":"object","properties":{}}}}]`)
			}
			if tc.choice == nil {
				delete(body, "tool_choice")
			}
			if strings.HasPrefix(tc.name, "weather") || tc.name == "invalidNamed" {
				body["tools"] = json.RawMessage(`[{"type":"function","function":{"name":"lookup_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`)
			}
			required := !tc.carrier && tc.choice == "required"
			if required {
				body["tools"] = []obj{{"type": "function", "function": obj{"name": "other"}}, weather}
			}
			raw, _ := json.Marshal(body)
			w := httptest.NewRecorder()
			path := "/api/backends/chat-completions/generate"
			if !tc.stream {
				path = "/api/v1/chat/completions"
			}
			mux.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(string(raw))))
			out := w.Body.String()
			if strings.HasPrefix(tc.name, "invalid") {
				if (!tc.stream && w.Code != 502) || !strings.Contains(out, `"error"`) || strings.Contains(out, `"stop"`) {
					t.Fatal(w.Code, out)
				}
				return
			}
			if w.Code != 200 {
				t.Fatal(out)
			}
			input, _ := os.ReadFile(filepath.Join(dir, "input"))
			if required && !strings.Contains(string(input), "MUST call one declared function") {
				t.Fatal(string(input))
			}
			for _, part := range []string{"part one\npart two", "[Tool Call: read_turn_input({})]", "[Tool Result: read_turn_input (a)]\nreal input"} {
				if !strings.Contains(string(input), part) {
					t.Fatal(string(input))
				}
			}
			if strings.HasPrefix(tc.name, "weather") && tc.choice != "none" && (!strings.Contains(string(input), "city") || strings.Contains(string(input), "automatically packages")) {
				t.Fatal(string(input))
			}
			if strings.HasPrefix(tc.name, "weather") && (tc.choice == "auto" || tc.choice == nil) && !strings.Contains(string(input), "Answer in plain text or") {
				t.Fatal(string(input))
			}
			args, _ := os.ReadFile(filepath.Join(dir, "args"))
			if strings.Contains(string(args), "stale.invalid") || tc.carrier && !strings.Contains(strings.TrimSpace(string(args))[strings.LastIndex(strings.TrimSpace(string(args)), "\n")+1:], "danger-full-access") {
				t.Fatal(string(args))
			}
			var arguments, content, finish string
			var usage int
			lines := []string{out}
			if tc.stream {
				if !strings.HasSuffix(out, "data: [DONE]\n\n") || !strings.Contains(out, "reasoning_content") {
					t.Fatal(out)
				}
				lines = strings.Split(strings.TrimSuffix(out, "data: [DONE]\n\n"), "\n\n")
			}
			for _, line := range lines {
				if line == "" {
					continue
				}
				var chunk struct {
					Object  string
					Choices []struct {
						Delta, Message llm.Message
						Finish         string `json:"finish_reason"`
					}
					Usage llm.Usage
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
					t.Fatal(err)
				}
				if !tc.stream && chunk.Object != "chat.completion" {
					t.Fatal(out)
				}
				usage += chunk.Usage.TotalTokens
				for _, choice := range chunk.Choices {
					m := choice.Message
					if tc.stream {
						m = choice.Delta
					}
					content += m.Content
					for _, call := range m.ToolCalls {
						arguments += call.Function.Arguments
					}
					if choice.Finish != "" {
						finish = choice.Finish
					}
				}
			}
			if usage == 0 {
				t.Fatal(out)
			}
			if tc.carrier {
				var decoded map[string]string
				want := tc.text
				if strings.HasPrefix(want, "{") {
					want = "ready"
				}
				if finish != "tool_calls" || json.Unmarshal([]byte(arguments), &decoded) != nil || decoded["response"] != want || content != "" {
					t.Fatal(out)
				}
			} else if strings.HasSuffix(tc.name, "Call") || required {
				if !strings.Contains(out, `"lookup_weather"`) || arguments != `{"city":"Rome"}` || finish != "tool_calls" || content != "" {
					t.Fatal(out)
				}
			} else if tc.name == "actions" {
				if !strings.Contains(out, "action_started") || !strings.Contains(out, "action_completed") || strings.Contains(content, "vw_actions") || !strings.Contains(content, "finished") || finish != "stop" {
					t.Fatal(out)
				}
			} else if content != tc.text || finish != "stop" {
				t.Fatal(out)
			}
		})
	}
}

func TestCarrierFragments(t *testing.T) {
	for _, text := range []string{"", "hello", "  plain\ntext", "⟦U:4F60 597D⟧", `{"response":"hello"}`, `{"response":42}`, `{"response": broken`} {
		var args string
		c := carrierStream{field: "response", send: func(call map[string]any) { args += call["function"].(map[string]string)["arguments"] }}
		for _, r := range text {
			c.push(string(r), false)
			if !strings.HasPrefix(strings.TrimSpace(text), "{") && strings.TrimSpace(string(r)) != "" && args == "" {
				t.Fatal("delayed prose", text)
			}
		}
		c.push("", true)
		want := text
		if text == `{"response":"hello"}` {
			want = "hello"
		}
		for _, result := range []string{args, carrierArguments("response", text)} {
			var decoded map[string]string
			if json.Unmarshal([]byte(result), &decoded) != nil || decoded["response"] != want {
				t.Fatalf("%q: %s", text, result)
			}
		}
	}
}
