package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

// EndpointDoc describes one local VoidWaifu HTTP API endpoint in machine-readable form.
type EndpointDoc struct {
	Method      string         `json:"method"`
	Path        string         `json:"path"`
	Category    string         `json:"category"`
	Summary     string         `json:"summary"`
	RequestBody map[string]any `json:"request_body,omitempty"`
	Notes       string         `json:"notes,omitempty"`
}

// UIActionDoc describes one direct Web UI navigation or presentation action supported by the live event bus.
type UIActionDoc struct {
	Type    string         `json:"type"`
	Summary string         `json:"summary"`
	Params  map[string]any `json:"params"`
}

// APISpec is the self-documenting capability manifest exposed to both the AI control agent and clients.
type APISpec struct {
	App       string        `json:"app"`
	Version   string        `json:"version"`
	BasePath  string        `json:"base_path"`
	Endpoints []EndpointDoc `json:"endpoints"`
	UIActions []UIActionDoc `json:"ui_actions"`
}

// BuildAPISpec returns the complete, authoritative specification of VoidWaifu API endpoints
// and live UI control actions available to the Natural-Language Control Agent.
func BuildAPISpec() APISpec {
	return APISpec{
		App:      "VoidWaifu",
		Version:  "2.0.0",
		BasePath: "/api/v1",
		Endpoints: []EndpointDoc{
			// Characters
			{
				Method:   "GET",
				Path:     "/api/v1/characters",
				Category: "characters",
				Summary:  "List all character cards ({ characters: [...] }).",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/characters/{avatar}",
				Category: "characters",
				Summary:  "Get a single character card by avatar filename (e.g. Seraphina.png) or character name.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/characters/save",
				Category: "characters",
				Summary:  "Create or update a SillyTavern-compatible PNG character card and return the saved card including canonical avatar filename.",
				RequestBody: map[string]any{
					"avatar":                    "optional existing avatar filename e.g. Seraphina.png (omit when creating a new character)",
					"name":                      "Character display name (required)",
					"description":               "Detailed appearance, lore, backstory, abilities, and role",
					"personality":               "Core traits, demeanor, speech patterns, and quirks",
					"scenario":                  "Current scene context and relationship with {{user}}",
					"first_mes":                 "Vivid opening greeting message in character",
					"mes_example":               "Optional example dialogue using <START> blocks",
					"creator_notes":             "Optional creator notes",
					"system_prompt":             "Optional character-specific system prompt",
					"post_history_instructions": "Optional post-history instructions",
					"alternate_greetings":       []string{"Optional alternate opening greeting"},
					"tags":                      []string{"tag1", "tag2"},
				},
				Notes: "Automatically generates a placeholder PNG card on disk when creating a new character. Returns the saved CharacterCard JSON with canonical avatar filename.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/characters/delete",
				Category: "characters",
				Summary:  "Delete a character card and optionally its chat history.",
				RequestBody: map[string]any{
					"avatar":       "Name.png",
					"delete_chats": false,
				},
			},

			// World Info
			{
				Method:   "GET",
				Path:     "/api/v1/worldinfo",
				Category: "worldinfo",
				Summary:  "List all World Info lorebook names ({ worlds: [...] }).",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/worldinfo/{name}",
				Category: "worldinfo",
				Summary:  "Fetch a World Info lorebook and all of its entries.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/worldinfo/save",
				Category: "worldinfo",
				Summary:  "Create or overwrite a World Info lorebook JSON file.",
				RequestBody: map[string]any{
					"name": "LorebookName",
					"book": map[string]any{
						"name": "LorebookName",
						"entries": map[string]any{
							"0": map[string]any{
								"uid":            0,
								"key":            []string{"primary_keyword", "alias"},
								"keysecondary":   []string{},
								"comment":        "Entry title or label",
								"content":        "Rich world-building lore injected when keywords match",
								"constant":       false,
								"selective":      true,
								"selectiveLogic": 0,
								"order":          100,
								"position":       0,
								"depth":          4,
								"disable":        false,
								"probability":    100,
								"useProbability": true,
							},
						},
					},
				},
				Notes: "Supports multiple entries keyed by stringified UID ('0', '1', '2', ...). Set constant:true for always-active world rules.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/worldinfo/delete",
				Category: "worldinfo",
				Summary:  "Delete a World Info lorebook by name.",
				RequestBody: map[string]any{
					"name": "LorebookName",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/worldinfo/scan",
				Category: "worldinfo",
				Summary:  "Dry-run World Info keyword scanning against sample texts and return matched entries and token usage.",
				RequestBody: map[string]any{
					"worlds":       []string{"LorebookName"},
					"character":    "optional avatar filename",
					"texts":        []string{"Recent message text to scan"},
					"scan_depth":   4,
					"token_budget": 1024,
				},
			},

			// Settings
			{
				Method:   "GET",
				Path:     "/api/v1/settings",
				Category: "settings",
				Summary:  "Read the user's SillyTavern/VoidWaifu settings.json (active worlds, theme, language, persona, preset defaults).",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/settings",
				Category: "settings",
				Summary:  "Deep-merge a partial patch into settings.json (activate global World Info books, theme, language, persona, active OpenAI preset).",
				RequestBody: map[string]any{
					"name1":           "User display persona name",
					"voidwaifu_theme": "light | obsidian",
					"language":        "zh-cn | en | ja | ko",
					"world_info_settings": map[string]any{
						"world_info": map[string]any{
							"globalSelect": []string{"BookName"},
						},
						"world_info_depth":  4,
						"world_info_budget": 25,
					},
					"oai_settings": map[string]any{
						"preset_settings_openai": "PresetName",
					},
				},
				Notes: "Performs recursive deep merge on objects, while arrays such as globalSelect are replaced wholesale; GET /api/v1/settings first if preserving existing globalSelect entries.",
			},

			// Chats
			{
				Method:   "GET",
				Path:     "/api/v1/chats?character={avatar}",
				Category: "chats",
				Summary:  "List saved JSONL chat sessions for a character.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/chats/get?character={avatar}&file={file_name}",
				Category: "chats",
				Summary:  "Read the header and messages of a specific character chat session.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/chats/create",
				Category: "chats",
				Summary:  "Create a new chat session for a character, auto-seeding first_mes from the character card.",
				RequestBody: map[string]any{
					"character": "Name.png",
					"user_name": "optional user persona name",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/chats/append",
				Category: "chats",
				Summary:  "Append one or more chat messages to an existing chat file.",
				RequestBody: map[string]any{
					"character":     "Name.png",
					"file_name":     "2026-12-14@18h40m00s.jsonl",
					"expected_size": -1,
					"messages": []map[string]any{
						{
							"name":    "User",
							"is_user": true,
							"mes":     "Message text",
						},
					},
				},
				Notes: "Pass expected_size: -1 to skip optimistic file-size conflict checks when appending.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/chats/delete",
				Category: "chats",
				Summary:  "Delete a specific chat file belonging to a character.",
				RequestBody: map[string]any{
					"character": "Name.png",
					"file_name": "chat.jsonl",
				},
			},
			{
				Method:   "GET",
				Path:     "/api/v1/chats/search?q={query}",
				Category: "chats",
				Summary:  "Full-text search across chats (optional &character={avatar}&limit=50).",
			},

			// Presets
			{
				Method:   "GET",
				Path:     "/api/v1/presets",
				Category: "presets",
				Summary:  "List all OpenAI/Chat Completion presets and category presets.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/presets/openai/{name}",
				Category: "presets",
				Summary:  "Fetch a specific OpenAI / Chat Completion preset by name.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/presets/openai/save",
				Category: "presets",
				Summary:  "Create or update an OpenAI / Chat Completion preset.",
				RequestBody: map[string]any{
					"name": "PresetName",
					"preset": map[string]any{
						"temperature":        0.9,
						"top_p":              0.95,
						"openai_max_context": 16384,
						"openai_max_tokens":  2048,
						"prompts": []map[string]any{
							{
								"identifier":    "main",
								"name":          "Main Prompt",
								"system_prompt": true,
								"role":          "system",
								"content":       "System instruction text",
							},
						},
						"prompt_order": []map[string]any{
							{
								"character_id": 100001,
								"order": []map[string]any{
									{
										"identifier": "main",
										"enabled":    true,
									},
								},
							},
						},
					},
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/presets/openai/delete",
				Category: "presets",
				Summary:  "Delete an OpenAI preset by name.",
				RequestBody: map[string]any{
					"name": "PresetName",
				},
			},

			// Multi-Agent Arena Rooms
			{
				Method:   "GET",
				Path:     "/api/v1/rooms",
				Category: "rooms",
				Summary:  "List all Multi-Agent Arena rooms and detected CLI drivers.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/rooms/save",
				Category: "rooms",
				Summary:  "Create or update a Multi-Agent Arena room and its participating agents.",
				RequestBody: map[string]any{
					"name":            "Room Display Name",
					"description":     "Scenario or discussion topic",
					"mode":            "autonomous | round_robin | natural | manual",
					"max_auto_rounds": 4,
					"worlds":          []string{"OptionalSharedWorldBook"},
					"voidwaifu_agents": []map[string]any{
						{
							"name":          "Agent Name",
							"driver":        "codex | claude | grok | agy | llm",
							"character":     "OptionalCharacter.png",
							"system_prompt": "Role and personality instructions",
							"color":         "#00F0FF",
							"enabled":       true,
						},
					},
				},
				Notes: "Include existing room id to update a room in place; omit id to create a new room.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/rooms/delete",
				Category: "rooms",
				Summary:  "Delete a Multi-Agent Arena room by id.",
				RequestBody: map[string]any{
					"id":          "room_id",
					"delete_chat": false,
				},
			},
			{
				Method:   "GET",
				Path:     "/api/v1/rooms/{id}/messages",
				Category: "rooms",
				Summary:  "Fetch the transcript header and messages for a Multi-Agent Arena room.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/rooms/{id}/clear",
				Category: "rooms",
				Summary:  "Clear all messages in a Multi-Agent Arena room.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/rooms/{id}/run",
				Category: "rooms",
				Summary:  "Execute one or more multi-agent conversation rounds inside a room (defaults to stream:false when called via agent).",
				RequestBody: map[string]any{
					"prompt":          "Topic or message for the agents",
					"mode":            "autonomous | round_robin | natural | manual",
					"rounds":          3,
					"target_agent_id": "optional specific agent id",
					"stream":          false,
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/generate",
				Category: "generation",
				Summary:  "Execute a character chat completion turn via the active CLI engine (codex/claude/grok/agy).",
				RequestBody: map[string]any{
					"character": "Name.png",
					"chat_file": "optional chat.jsonl",
					"prompt":    "User prompt text",
					"provider":  "openai | anthropic | codex | claude | grok | agy",
					"preset":    "optional preset name",
					"stream":    false,
				},
			},

			// CLI Engines, Secrets, Encrypted Sync, PocketAgent & Sub-Agent
			{
				Method:   "GET",
				Path:     "/api/v1/engines",
				Category: "engines",
				Summary:  "Inspect local CLI execution engines (codex, claude, grok, agy) availability and provider routing table.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/secrets",
				Category: "system",
				Summary:  "List masked summaries of configured secret keys.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/secrets",
				Category: "system",
				Summary:  "Save or update an API key/secret in secrets.json.",
				RequestBody: map[string]any{
					"key":   "api_key_openai | api_key_claude | api_key_xai | api_key_custom",
					"value": "secret value",
					"label": "optional label",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/secrets/delete",
				Category: "system",
				Summary:  "Delete a stored secret key.",
				RequestBody: map[string]any{
					"key": "api_key_openai",
				},
			},
			{
				Method:   "GET",
				Path:     "/api/v1/sync/status",
				Category: "sync",
				Summary:  "Check Google Cloud zero-knowledge encrypted sync configuration and vault lock status.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/configure",
				Category: "sync",
				Summary:  "Configure Google Drive, GCS, or Local encrypted sync backend.",
				RequestBody: map[string]any{
					"provider":        "gdrive | gcs | local",
					"include_secrets": false,
					"gdrive":          map[string]any{"space": "appDataFolder"},
					"gcs":             map[string]any{"bucket": "bucket-name", "prefix": "voidwaifu"},
					"local":           map[string]any{"root_dir": "/path/to/mirror"},
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/init",
				Category: "sync",
				Summary:  "Initialize a new zero-knowledge post-quantum encrypted vault and return the one-time Recovery Key.",
				RequestBody: map[string]any{
					"passphrase": "vault passphrase",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/unlock",
				Category: "sync",
				Summary:  "Unlock the encrypted sync vault with passphrase + recovery key.",
				RequestBody: map[string]any{
					"passphrase":   "vault passphrase",
					"recovery_key": "vwk1-...",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/lock",
				Category: "sync",
				Summary:  "Lock the encrypted sync vault and zeroize in-memory keys.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/push",
				Category: "sync",
				Summary:  "Encrypt and push local user data to Google Cloud / remote mirror.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/pull",
				Category: "sync",
				Summary:  "Pull, verify Ed25519 anti-rollback manifest, and decrypt remote data.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/sync",
				Category: "sync",
				Summary:  "Run bidirectional three-way encrypted sync.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/sync/rotate",
				Category: "sync",
				Summary:  "Rotate epoch with ML-KEM-768 + X25519 post-quantum heal and optional prior epoch purge.",
				RequestBody: map[string]any{
					"purge_prior": true,
				},
			},
			{
				Method:   "GET",
				Path:     "/api/v1/sync/audit",
				Category: "sync",
				Summary:  "Run a security audit on the encrypted cloud sync configuration.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/pocketagent/status",
				Category: "pocketagent",
				Summary:  "Inspect vendored PocketAgent bridge status and PID.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/pocketagent/config",
				Category: "pocketagent",
				Summary:  "Read the PocketAgent bridge YAML configuration.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/pocketagent/config",
				Category: "pocketagent",
				Summary:  "Save the PocketAgent bridge YAML configuration.",
				RequestBody: map[string]any{
					"content": "gateway:\n  port: 18790\n",
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/pocketagent/init",
				Category: "pocketagent",
				Summary:  "Initialize default PocketAgent YAML configuration.",
				RequestBody: map[string]any{
					"force": false,
				},
			},
			{
				Method:   "POST",
				Path:     "/api/v1/pocketagent/start",
				Category: "pocketagent",
				Summary:  "Start the PocketAgent bridge subprocess.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/pocketagent/stop",
				Category: "pocketagent",
				Summary:  "Stop the PocketAgent bridge subprocess.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/pocketagent/logs?lines=100",
				Category: "pocketagent",
				Summary:  "Tail recent PocketAgent gateway logs.",
			},
			{
				Method:   "GET",
				Path:     "/api/v1/agent/spec",
				Category: "agent",
				Summary:  "Read the live VoidWaifu API specification.",
			},
			{
				Method:   "POST",
				Path:     "/api/v1/agent/run",
				Category: "agent",
				Summary:  "Delegate a sub-task to another Control/Coding Agent run (supports different provider/model/work_dir).",
				RequestBody: map[string]any{
					"prompt":   "Sub-task instructions",
					"provider": "codex | claude | grok | agy",
					"work_dir": "optional working directory",
					"sandbox":  "danger-full-access",
					"stream":   false,
				},
			},
		},
		UIActions: []UIActionDoc{
			{
				Type:    "navigate",
				Summary: "Switch the active VoidWaifu Web UI view.",
				Params: map[string]any{
					"view": "thread | characters | worldinfo | presets | sync | pocketagent",
				},
			},
			{
				Type:    "select_thread",
				Summary: "Switch the unified console directly to a specific thread by ID.",
				Params: map[string]any{
					"thread_id": "thr_...",
				},
			},
			{
				Type:    "select_character",
				Summary: "Select a character in the chat workspace and optionally open a specific chat file.",
				Params: map[string]any{
					"avatar":    "Name.png",
					"chat_file": "optional chat file name",
				},
			},
			{
				Type:    "select_room",
				Summary: "Select and open a Multi-Agent Arena room.",
				Params: map[string]any{
					"room_id": "room_id",
				},
			},
			{
				Type:    "select_world",
				Summary: "Open a specific World Info lorebook in the World Info view.",
				Params: map[string]any{
					"name": "LorebookName",
				},
			},
			{
				Type:    "select_preset",
				Summary: "Open a specific OpenAI preset in the Presets view.",
				Params: map[string]any{
					"name": "PresetName",
				},
			},
			{
				Type:    "set_theme",
				Summary: "Apply a UI visual theme immediately in the live browser.",
				Params: map[string]any{
					"theme": "light | obsidian",
				},
			},
			{
				Type:    "set_language",
				Summary: "Switch the UI display language immediately in the live browser.",
				Params: map[string]any{
					"language": "zh-cn | en | ja | ko",
				},
			},
		},
	}
}

// FormatSpecForPrompt renders BuildAPISpec into a compact, structured reference suitable for
// injection into the Control Agent's system prompt.
func FormatSpecForPrompt() string {
	spec := BuildAPISpec()
	var b strings.Builder

	fmt.Fprintf(&b, "## %s Live Local API Specification (v%s, base: %s)\n\n", spec.App, spec.Version, spec.BasePath)
	b.WriteString("### HTTP API Endpoints\n")

	lastCategory := ""
	for _, ep := range spec.Endpoints {
		if ep.Category != lastCategory {
			if lastCategory != "" {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "#### %s\n", strings.ToUpper(ep.Category))
			lastCategory = ep.Category
		}
		fmt.Fprintf(&b, "- `%s %s` — %s\n", ep.Method, ep.Path, ep.Summary)
		if len(ep.RequestBody) > 0 {
			if raw, err := json.Marshal(ep.RequestBody); err == nil {
				fmt.Fprintf(&b, "  Body: `%s`\n", string(raw))
			}
		}
		if ep.Notes != "" {
			fmt.Fprintf(&b, "  Note: %s\n", ep.Notes)
		}
	}

	b.WriteString("\n### Live UI Control Actions\n")
	for _, ua := range spec.UIActions {
		rawParams, _ := json.Marshal(ua.Params)
		fmt.Fprintf(&b, "- `%s` — %s Params: `%s`\n", ua.Type, ua.Summary, string(rawParams))
	}

	return b.String()
}
