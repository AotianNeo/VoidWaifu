package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/llm"
)

// ResolvePreset loads the target OpenAI preset using explicit override, active settings.json preset,
// "Default", first available preset, or a built-in fallback.
func (e *Engine) ResolvePreset(name string) (*compat.OpenAIPreset, string) {
	if e != nil && e.Store != nil && e.Store.Presets != nil {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			if p, err := e.Store.Presets.GetOpenAI(trimmed); err == nil && p != nil {
				return p, presetDisplayName(p, trimmed)
			}
		}

		if settings, err := e.Store.Presets.GetSettings(); err == nil && settings != nil {
			if activeName := nestedString(settings, "oai_settings", "preset_settings_openai"); activeName != "" {
				if p, err := e.Store.Presets.GetOpenAI(activeName); err == nil && p != nil {
					return p, presetDisplayName(p, activeName)
				}
			}
		}

		if p, err := e.Store.Presets.GetOpenAI("Default"); err == nil && p != nil {
			return p, presetDisplayName(p, "Default")
		}

		if names, err := e.Store.Presets.ListOpenAI(); err == nil && len(names) > 0 {
			if p, err := e.Store.Presets.GetOpenAI(names[0]); err == nil && p != nil {
				return p, presetDisplayName(p, names[0])
			}
		}
	}

	def := builtinDefaultPreset()
	return def, def.Name
}

// ResolveWorlds combines the character's embedded character_book, character-linked world,
// active global worlds from settings.json, and extra requested worlds with deduplication.
func (e *Engine) ResolveWorlds(char *compat.CharacterCard, extraWorldNames []string) []*compat.WorldInfoBook {
	var books []*compat.WorldInfoBook
	seen := make(map[string]struct{})

	addBook := func(book *compat.WorldInfoBook) {
		if book == nil {
			return
		}
		key := strings.ToLower(strings.TrimSpace(book.Name))
		if key != "" {
			if _, exists := seen[key]; exists {
				return
			}
			seen[key] = struct{}{}
		}
		books = append(books, book)
	}

	loadByName := func(rawName string) {
		if e == nil || e.Store == nil || e.Store.Worlds == nil {
			return
		}
		clean := strings.TrimSpace(rawName)
		clean = strings.TrimSuffix(clean, ".json")
		clean = strings.TrimSuffix(clean, ".JSON")
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, exists := seen[key]; exists {
			return
		}
		book, err := e.Store.Worlds.Get(clean)
		if err != nil || book == nil {
			return
		}
		seen[key] = struct{}{}
		if book.Name == "" {
			book.Name = clean
		}
		books = append(books, book)
	}

	// 1. Character embedded book
	if char != nil && char.CharacterBook != nil {
		addBook(char.CharacterBook)
	}

	// 2. Character linked world (extensions.world)
	if char != nil && char.Extensions != nil {
		if linked, ok := char.Extensions["world"].(string); ok && strings.TrimSpace(linked) != "" {
			loadByName(linked)
		}
	}

	// 3. Global worlds from settings.json
	if e != nil && e.Store != nil && e.Store.Presets != nil {
		if settings, err := e.Store.Presets.GetSettings(); err == nil && settings != nil {
			for _, wName := range nestedStringSlice(settings, "world_info_settings", "world_info", "globalSelect") {
				loadByName(wName)
			}
			for _, wName := range nestedStringSlice(settings, "world_info", "globalSelect") {
				loadByName(wName)
			}
		}
	}

	// 4. Explicit extra worlds
	for _, wName := range extraWorldNames {
		loadByName(wName)
	}

	return books
}

// ResolveConnection determines provider, baseURL, model, and apiKey from explicit options,
// active settings.json, active preset, secrets.json, and environment variables.
// User settings take priority over SillyTavern preset defaults, and direct CLI login profiles
// (codex, claude-cli, agy-cli, grok-cli) are strictly isolated from stale custom_model,
// custom_url, and reverse_proxy fields imported from other providers or presets.
func (e *Engine) ResolveConnection(opts ExecOptions, preset *compat.OpenAIPreset) (provider, baseURL, model, apiKey string) {
	var settings map[string]any
	if e != nil && e.Store != nil && e.Store.Presets != nil {
		settings, _ = e.Store.Presets.GetSettings()
	}

	// 1. Provider: explicit opts -> user settings -> env -> preset fallback
	rawProvider := strings.TrimSpace(opts.Provider)
	if rawProvider == "" && settings != nil {
		rawProvider = nestedString(settings, "oai_settings", "chat_completion_source")
		if rawProvider == "" {
			rawProvider = nestedString(settings, "provider")
		}
	}
	if rawProvider == "" {
		rawProvider = firstNonEmptyEnv("VOIDWAIFU_PROVIDER")
	}
	if rawProvider == "" && preset != nil {
		rawProvider = strings.TrimSpace(preset.ChatCompletionSource)
	}
	provider = llm.NormalizeProvider(rawProvider)
	directCLI := IsDirectCLIProfile(provider)

	// 2. Model: explicit opts -> provider-scoped user settings -> env -> preset (non-direct only) -> default
	model = strings.TrimSpace(opts.Model)
	if model == "" && settings != nil {
		model = settingsModelForProvider(settings, provider)
	}
	if model == "" {
		model = firstNonEmptyEnv("VOIDWAIFU_MODEL")
	}
	if model == "" && !directCLI && preset != nil {
		model = presetModelForProvider(preset, provider)
	}
	if model == "" {
		model = defaultModelForProvider(provider)
	}

	// 3. Base URL: strictly isolated for direct CLI profiles so stale SillyTavern custom_url / reverse_proxy
	// never hijack local CLI authentication or ~/.codex/config.toml routing.
	baseURL = strings.TrimSpace(opts.BaseURL)
	if baseURL == "" && settings != nil {
		settingsProvider := settingsActiveProvider(settings)
		if directCLI {
			if settingsProvider == provider {
				baseURL = nestedString(settings, "base_url")
			}
		} else {
			if settingsProvider == provider {
				baseURL = nestedString(settings, "base_url")
			}
			if baseURL == "" && (provider == "custom" || provider == "ollama") {
				baseURL = nestedString(settings, "oai_settings", "custom_url")
			}
			if baseURL == "" && provider != "custom" && provider != "ollama" {
				baseURL = nestedString(settings, "oai_settings", "reverse_proxy")
			}
		}
	}
	if baseURL == "" && !directCLI && preset != nil {
		if (provider == "custom" || provider == "ollama" || provider == "deepseek") && strings.TrimSpace(preset.CustomURL) != "" {
			baseURL = strings.TrimSpace(preset.CustomURL)
		} else if rp := nestedString(preset.Raw, "reverse_proxy"); rp != "" {
			baseURL = rp
		}
	}
	if baseURL == "" {
		baseURL = envBaseURLForProvider(provider)
	}
	if baseURL == "" {
		baseURL = llm.DefaultBaseURL(provider)
	}
	baseURL = strings.TrimRight(baseURL, "/")

	// 4. API Key (explicit -> secrets.json -> environment)
	apiKey = strings.TrimSpace(opts.APIKey)
	if apiKey == "" && e != nil && e.Store != nil && e.Store.Secrets != nil {
		if secretKey := llm.SecretKeyForProvider(provider); secretKey != "" {
			apiKey = strings.TrimSpace(e.Store.Secrets.GetActive(secretKey))
		}
	}
	if apiKey == "" {
		apiKey = envAPIKeyForProvider(provider)
	}

	// 5. Auto-default to local codex CLI when no explicit provider or API key is configured.
	if strings.TrimSpace(opts.Provider) == "" && apiKey == "" && llm.SecretKeyForProvider(provider) != "" {
		if llm.DetectCLIProviders()["codex"] {
			provider = "codex"
			if strings.TrimSpace(opts.BaseURL) == "" {
				baseURL = ""
			}
			if strings.TrimSpace(opts.Model) == "" {
				model = firstNonEmptyEnv("VOIDWAIFU_MODEL")
			}
		}
	}

	// Avoid passing SillyTavern's fictional default preset placeholders to real CLI engines.
	if strings.TrimSpace(opts.Model) == "" && isPlaceholderModel(model) {
		model = ""
	}

	return provider, baseURL, model, apiKey
}

// BuildPromptForTurn loads character, preset, worlds, and chat history without modifying disk,
// then compiles the prompt for the requested turn.
func (e *Engine) BuildPromptForTurn(opts ExecOptions) (*PromptBuildResult, *compat.CharacterCard, *compat.OpenAIPreset, *compat.ChatLoadResult, error) {
	if e == nil || e.Store == nil {
		return nil, nil, nil, nil, errors.New("engine store is not initialized")
	}
	if opts.RawMode {
		built := BuildPrompt(PromptBuildRequest{
			RawMode: true, RawMessages: opts.RawMessages, SystemPrompt: opts.SystemPrompt,
			MaxContext: opts.MaxContext, MaxTokens: opts.MaxTokens,
		})
		return built, &compat.CharacterCard{}, nil, nil, nil
	}

	var settings map[string]any
	if e.Store.Presets != nil {
		settings, _ = e.Store.Presets.GetSettings()
	}

	charRef := strings.TrimSpace(opts.Character)
	if charRef == "" && settings != nil {
		charRef = nestedString(settings, "active_character")
	}
	if charRef == "" {
		return nil, nil, nil, nil, errors.New("character is required")
	}

	char, err := e.Store.Characters.Get(charRef)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load character %q: %w", charRef, err)
	}

	preset, _ := e.ResolvePreset(opts.Preset)
	var worlds []*compat.WorldInfoBook
	if !opts.SkipWorldInfo {
		worlds = e.ResolveWorlds(char, opts.Worlds)
	}

	userName := strings.TrimSpace(opts.UserName)
	if userName == "" && settings != nil {
		userName = nestedString(settings, "name1")
		if userName == "" {
			userName = nestedString(settings, "username")
		}
	}
	if userName == "" {
		userName = "User"
	}

	persona := opts.Persona
	if strings.TrimSpace(persona) == "" && settings != nil {
		persona = nestedString(settings, "power_user", "persona_description")
	}

	// Load chat history read-only.
	var chatRes *compat.ChatLoadResult
	chatFile := strings.TrimSpace(opts.ChatFile)
	if chatFile != "" {
		chatRes, err = e.Store.Chats.GetChat(char.Avatar, chatFile)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("load chat %q: %w", chatFile, err)
		}
	} else {
		chats, listErr := e.Store.Chats.ListChats(char.Avatar)
		if listErr == nil && len(chats) > 0 {
			if loaded, getErr := e.Store.Chats.GetChat(char.Avatar, chats[0].FileName); getErr == nil {
				chatRes = loaded
			}
		}
	}

	var history []compat.ChatMessage
	if chatRes != nil {
		history = chatRes.Messages
	} else if strings.TrimSpace(char.FirstMes) != "" {
		history = []compat.ChatMessage{
			{
				Name:   char.Name,
				IsUser: false,
				Mes:    char.FirstMes,
			},
		}
	}

	maxContext := opts.MaxContext
	if maxContext <= 0 && preset != nil && preset.MaxContext > 0 {
		maxContext = preset.MaxContext
	}
	if maxContext <= 0 {
		maxContext = 8192
	}

	maxTokens := opts.MaxTokens
	if maxTokens <= 0 && preset != nil && preset.MaxTokens > 0 {
		maxTokens = preset.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = 512
	}

	scanDepth := 4
	wiBudget := 0
	wiCaseSens := false
	wiWholeWords := true
	if settings != nil {
		if d, ok := nestedInt(settings, "world_info_settings", "world_info_depth"); ok && d > 0 {
			scanDepth = d
		}
		if capTokens, ok := nestedInt(settings, "world_info_settings", "world_info_budget_cap"); ok && capTokens > 0 {
			wiBudget = capTokens
		} else if pct, ok := nestedInt(settings, "world_info_settings", "world_info_budget"); ok && pct > 0 && pct <= 100 {
			wiBudget = (maxContext * pct) / 100
		}
		if cs, ok := nestedBool(settings, "world_info_settings", "world_info_case_sensitive"); ok {
			wiCaseSens = cs
		}
		if ww, ok := nestedBool(settings, "world_info_settings", "world_info_match_whole_words"); ok {
			wiWholeWords = ww
		}
	}

	// Browser interceptors can edit or remove the pending user turn too.
	// Keep opts.Prompt intact for persistence and avoid appending it twice.
	incoming := opts.Prompt
	if opts.ChatOverride != nil && opts.ChatOverrideIncludesPrompt {
		incoming = ""
	}
	built := BuildPrompt(PromptBuildRequest{
		Character:        char,
		Preset:           preset,
		Worlds:           worlds,
		SkipWorldInfo:    opts.SkipWorldInfo,
		History:          history,
		ChatOverride:     opts.ChatOverride,
		UserMessage:      incoming,
		UserName:         userName,
		Persona:          persona,
		AuthorNote:       opts.AuthorNote,
		AuthorNoteDepth:  opts.AuthorNoteDepth,
		ExtensionPrompts: opts.ExtensionPrompts,
		MaxContext:       maxContext,
		MaxTokens:        maxTokens,
		WorldScanDepth:   scanDepth,
		WorldTokenBudget: wiBudget,
		WorldCaseSens:    wiCaseSens,
		WorldWholeWords:  wiWholeWords,
	})

	return built, char, preset, chatRes, nil
}

// RunTurn executes a complete Codex-CLI-style turn lifecycle: context assembly, streaming generation,
// O(1) JSONL chat persistence, optional last-message export, and structured event emission.
func (e *Engine) RunTurn(ctx context.Context, opts ExecOptions, onEvent func(Event)) (*ExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if opts.RawMode {
		opts.Ephemeral = true
	}
	turnStart := time.Now()
	turnID := "turn_" + compat.RandomHex(6)

	emit := func(eventType string, data map[string]any) {
		if onEvent == nil {
			return
		}
		onEvent(Event{
			Type:      eventType,
			TurnID:    turnID,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Data:      data,
		})
	}

	fail := func(stage string, err error) (*ExecResult, error) {
		emit("error", map[string]any{
			"stage":   stage,
			"message": err.Error(),
		})
		return nil, err
	}

	// 1. engine.started
	emit("engine.started", map[string]any{
		"version":   config.GetVersion().Version,
		"turn_id":   turnID,
		"character": opts.Character,
		"dry_run":   opts.DryRun,
		"ephemeral": opts.Ephemeral,
	})

	// 2. Load context & build prompt
	built, char, preset, chatRes, err := e.BuildPromptForTurn(opts)
	if err != nil {
		return fail("context", err)
	}

	chatFileName := ""
	historyCount := 0
	if chatRes != nil {
		chatFileName = chatRes.FileName
		historyCount = len(chatRes.Messages)
	}
	presetName := ""
	if preset != nil {
		presetName = preset.Name
	}

	emit("context.loaded", map[string]any{
		"character":        char.Name,
		"chat_file":        chatFileName,
		"history_count":    historyCount,
		"preset":           presetName,
		"worlds_matched":   len(built.MatchedWorlds),
		"estimated_tokens": built.EstimatedTokens,
		"dropped_history":  built.DroppedHistory,
	})

	// 3. Resolve provider connection & emit turn.started
	provider, baseURL, model, apiKey := e.ResolveConnection(opts, preset)
	routedVia := llm.ResolveCLIEngine(provider)
	emit("turn.started", map[string]any{
		"provider":      provider,
		"model":         model,
		"routed_via":    routedVia,
		"message_count": len(built.Messages),
	})

	// Dry-run short-circuit: emit prompt payload without calling LLM or touching disk.
	if opts.DryRun {
		durMs := time.Since(turnStart).Milliseconds()
		emit("turn.completed", map[string]any{
			"usage":       llm.Usage{},
			"duration_ms": durMs,
			"saved":       false,
			"chat_file":   chatFileName,
			"routed_via":  routedVia,
			"dry_run":     true,
			"prompt":      built,
		})
		return &ExecResult{
			TurnID:          turnID,
			Character:       char.Name,
			CharacterAvatar: char.Avatar,
			ChatFile:        chatFileName,
			Preset:          presetName,
			Provider:        provider,
			Model:           model,
			RoutedVia:       routedVia,
			DurationMs:      durMs,
			Saved:           false,
			DryRun:          true,
			Prompt:          built,
		}, nil
	}

	if e.LLM == nil {
		return fail("generate", errors.New("LLM client is not initialized"))
	}

	// Build sampling parameters from overrides -> preset.
	temp := opts.Temperature
	if temp == nil && preset != nil && preset.Temperature > 0 {
		v := preset.Temperature
		temp = &v
	}
	topP := opts.TopP
	if topP == nil && preset != nil && preset.TopP > 0 {
		v := preset.TopP
		topP = &v
	}
	freqPen := opts.FrequencyPenalty
	if freqPen == nil && preset != nil && preset.FrequencyPenalty != 0 {
		v := preset.FrequencyPenalty
		freqPen = &v
	}
	presPen := opts.PresencePenalty
	if presPen == nil && preset != nil && preset.PresencePenalty != 0 {
		v := preset.PresencePenalty
		presPen = &v
	}
	stream := true
	if opts.Stream != nil {
		stream = *opts.Stream
	} else if preset != nil {
		stream = preset.StreamOpenAI
	}

	// Resolve effective sandbox mode (default "danger-full-access") and working directory.
	effectiveSandbox, effectiveWorkDir := e.ResolveWorkspace(opts)
	result, err := e.GenerateCompiled(ctx, e.LLM, opts, llm.GenerateRequest{
		Provider:         provider,
		BaseURL:          baseURL,
		APIKey:           apiKey,
		Model:            model,
		Messages:         built.Messages,
		Temperature:      temp,
		TopP:             topP,
		MaxTokens:        built.MaxTokens,
		FrequencyPenalty: freqPen,
		PresencePenalty:  presPen,
		Stop:             opts.Stop,
		Stream:           stream,
		Transport:        opts.Transport,
		Sandbox:          effectiveSandbox,
		WorkDir:          effectiveWorkDir,
		ReasoningEffort:  opts.ReasoningEffort,
		ExtraHeaders:     opts.ExtraHeaders,
	}, emit)
	if err != nil {
		return fail("generate", err)
	}
	finalContent, combinedReasoning, finishReason := result.Content, result.Reasoning, result.FinishReason
	toolEvents, executedActs, totalUsage, resolvedModel := result.ToolEvents, result.Actions, result.Usage, result.Model
	routedVia = result.RoutedVia
	// 5. item.completed
	itemCompletedPayload := map[string]any{
		"role":          "assistant",
		"content":       finalContent,
		"reasoning":     combinedReasoning,
		"finish_reason": finishReason,
	}
	if len(toolEvents) > 0 {
		itemCompletedPayload["tool_events"] = toolEvents
	}
	if len(executedActs) > 0 {
		itemCompletedPayload["actions"] = executedActs
	}
	emit("item.completed", itemCompletedPayload)

	// 6. Persist messages unless ephemeral
	saved := false
	if !opts.Ephemeral {
		userName := strings.TrimSpace(opts.UserName)
		if userName == "" {
			if settings, sErr := e.Store.Presets.GetSettings(); sErr == nil && settings != nil {
				userName = nestedString(settings, "name1")
				if userName == "" {
					userName = nestedString(settings, "username")
				}
			}
		}
		if userName == "" {
			userName = "User"
		}

		expectedSize := int64(0)
		expectedTailHash := ""
		if chatRes == nil || chatRes.FileName == "" {
			created, createErr := e.Store.Chats.CreateChat(char.Avatar, userName, char.Name, char.FirstMes, char.AlternateGreetings)
			if createErr != nil {
				return fail("save", fmt.Errorf("create chat: %w", createErr))
			}
			chatRes = created
		}
		chatFileName = chatRes.FileName
		expectedSize = chatRes.FileSize
		expectedTailHash = chatRes.TailHash

		sendDate := time.Now().Format("January 2, 2006 3:04pm")
		newMessages := make([]compat.ChatMessage, 0, 2)
		if strings.TrimSpace(opts.Prompt) != "" {
			newMessages = append(newMessages, compat.ChatMessage{
				Name:     userName,
				IsUser:   true,
				IsSystem: false,
				SendDate: sendDate,
				Mes:      opts.Prompt,
			})
		}

		extra := map[string]any{
			"api":        provider,
			"routed_via": routedVia,
			"sandbox":    effectiveSandbox,
		}
		if effectiveWorkDir != "" {
			extra["work_dir"] = effectiveWorkDir
		}
		if resolvedModel != "" {
			extra["model"] = resolvedModel
		}
		if combinedReasoning != "" {
			extra["reasoning"] = combinedReasoning
		}
		if len(toolEvents) > 0 {
			extra["tool_events"] = toolEvents
		}
		if len(executedActs) > 0 {
			extra["actions"] = executedActs
		}
		if totalUsage.CompletionTokens > 0 {
			extra["token_count"] = totalUsage.CompletionTokens
		}

		newMessages = append(newMessages, compat.ChatMessage{
			Name:     char.Name,
			IsUser:   false,
			IsSystem: false,
			SendDate: sendDate,
			Mes:      finalContent,
			Swipes:   []string{finalContent},
			SwipeID:  0,
			Extra:    extra,
		})

		newSize, _, appendErr := e.Store.Chats.AppendMessages(
			char.Avatar,
			chatFileName,
			expectedSize,
			expectedTailHash,
			newMessages,
		)
		if appendErr != nil {
			return fail("save", fmt.Errorf("append chat messages: %w", appendErr))
		}
		saved = true

		emit("session.saved", map[string]any{
			"character": char.Name,
			"chat_file": chatFileName,
			"file_size": newSize,
			"appended":  len(newMessages),
		})
	}

	// Optional last-message file output
	if strings.TrimSpace(opts.OutputLastMessage) != "" {
		if writeErr := compat.WriteFileAtomic(opts.OutputLastMessage, []byte(finalContent), 0o644); writeErr != nil {
			return fail("output", fmt.Errorf("write output-last-message: %w", writeErr))
		}
	}

	// 7. turn.completed
	durMs := time.Since(turnStart).Milliseconds()
	emit("turn.completed", map[string]any{
		"usage":       totalUsage,
		"duration_ms": durMs,
		"saved":       saved,
		"chat_file":   chatFileName,
		"routed_via":  routedVia,
	})

	return &ExecResult{
		TurnID:          turnID,
		Character:       char.Name,
		CharacterAvatar: char.Avatar,
		ChatFile:        chatFileName,
		Preset:          presetName,
		Provider:        provider,
		Model:           resolvedModel,
		RoutedVia:       routedVia,
		Content:         finalContent,
		Reasoning:       combinedReasoning,
		ToolEvents:      toolEvents,
		Actions:         executedActs,
		FinishReason:    finishReason,
		Usage:           totalUsage,
		DurationMs:      durMs,
		Saved:           saved,
	}, nil
}

// ---------------------------------------------------------------------------
// Internal resolution helpers
// ---------------------------------------------------------------------------

func presetDisplayName(p *compat.OpenAIPreset, fallback string) string {
	if p != nil && strings.TrimSpace(p.Name) != "" {
		return strings.TrimSpace(p.Name)
	}
	return fallback
}

func builtinDefaultPreset() *compat.OpenAIPreset {
	return &compat.OpenAIPreset{
		Name:                 "Default",
		ChatCompletionSource: "codex",
		Temperature:          1.0,
		TopP:                 1.0,
		MaxContext:           8192,
		MaxTokens:            1024,
		StreamOpenAI:         true,
		WIFormat:             "{0}",
		ScenarioFormat:       "{{scenario}}",
		PersonalityFormat:    "{{personality}}",
	}
}

func isPlaceholderModel(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "gpt-5.6-terra", "claude-sonnet-5", "gemini-3.7-flash", "or_website":
		return true
	default:
		return false
	}
}

// IsDirectCLIProfile identifies profiles isolated from upstream provider settings.
func IsDirectCLIProfile(provider string) bool {
	switch llm.NormalizeProvider(provider) {
	case "codex", "claude-cli", "agy-cli", "grok-cli":
		return true
	default:
		return false
	}
}

func settingsActiveProvider(settings map[string]any) string {
	if settings == nil {
		return ""
	}
	raw := nestedString(settings, "oai_settings", "chat_completion_source")
	if raw == "" {
		raw = nestedString(settings, "provider")
	}
	if raw == "" {
		return ""
	}
	return llm.NormalizeProvider(raw)
}

func presetModelForProvider(p *compat.OpenAIPreset, provider string) string {
	if p == nil {
		return ""
	}
	switch provider {
	case "openai":
		return strings.TrimSpace(p.OpenAIModel)
	case "anthropic":
		return strings.TrimSpace(p.ClaudeModel)
	case "google":
		return strings.TrimSpace(p.GoogleModel)
	case "openrouter":
		m := strings.TrimSpace(p.OpenRouterModel)
		if strings.EqualFold(m, "OR_Website") {
			return ""
		}
		return m
	case "custom", "ollama", "deepseek":
		if m := strings.TrimSpace(p.CustomModel); m != "" {
			return m
		}
		return ""
	default:
		return ""
	}
}

func settingsModelForProvider(settings map[string]any, provider string) string {
	if settings == nil {
		return ""
	}
	topLevelIfSameProvider := func() string {
		if settingsActiveProvider(settings) == provider {
			return nestedString(settings, "model")
		}
		return ""
	}

	switch provider {
	case "codex":
		if m := nestedString(settings, "oai_settings", "codex_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "claude-cli":
		if m := nestedString(settings, "oai_settings", "claude_cli_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "agy-cli":
		if m := nestedString(settings, "oai_settings", "agy_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "grok-cli":
		if m := nestedString(settings, "oai_settings", "grok_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "openai":
		if m := nestedString(settings, "oai_settings", "openai_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "anthropic":
		if m := nestedString(settings, "oai_settings", "claude_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "google":
		if m := nestedString(settings, "oai_settings", "google_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "openrouter":
		m := nestedString(settings, "oai_settings", "openrouter_model")
		if strings.EqualFold(m, "OR_Website") {
			m = ""
		}
		if m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "deepseek":
		if m := nestedString(settings, "oai_settings", "deepseek_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	case "custom", "ollama":
		if m := nestedString(settings, "oai_settings", "custom_model"); m != "" {
			return m
		}
		return topLevelIfSameProvider()
	default:
		return topLevelIfSameProvider()
	}
}

func defaultModelForProvider(provider string) string {
	switch provider {
	case "deepseek":
		return "deepseek-chat"
	default:
		return ""
	}
}

func envBaseURLForProvider(provider string) string {
	if v := firstNonEmptyEnv("VOIDWAIFU_BASE_URL"); v != "" {
		return v
	}
	if IsDirectCLIProfile(provider) {
		return ""
	}
	switch provider {
	case "openai":
		return firstNonEmptyEnv("OPENAI_BASE_URL", "OPENAI_API_BASE")
	case "anthropic":
		return firstNonEmptyEnv("ANTHROPIC_BASE_URL")
	case "google":
		return firstNonEmptyEnv("GEMINI_BASE_URL", "GOOGLE_API_BASE")
	case "openrouter":
		return firstNonEmptyEnv("OPENROUTER_BASE_URL")
	case "deepseek":
		return firstNonEmptyEnv("DEEPSEEK_BASE_URL")
	case "ollama":
		if host := firstNonEmptyEnv("OLLAMA_HOST"); host != "" {
			host = strings.TrimRight(host, "/")
			if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
				host = "http://" + host
			}
			if !strings.HasSuffix(host, "/v1") {
				host += "/v1"
			}
			return host
		}
		return ""
	default:
		return firstNonEmptyEnv("OPENAI_BASE_URL", "CUSTOM_BASE_URL")
	}
}

func envAPIKeyForProvider(provider string) string {
	if v := firstNonEmptyEnv("VOIDWAIFU_API_KEY"); v != "" {
		return v
	}
	switch provider {
	case "openai":
		return firstNonEmptyEnv("OPENAI_API_KEY")
	case "anthropic":
		return firstNonEmptyEnv("ANTHROPIC_API_KEY")
	case "google":
		return firstNonEmptyEnv("GEMINI_API_KEY", "GOOGLE_API_KEY")
	case "openrouter":
		return firstNonEmptyEnv("OPENROUTER_API_KEY")
	case "deepseek":
		return firstNonEmptyEnv("DEEPSEEK_API_KEY")
	case "ollama":
		return firstNonEmptyEnv("OLLAMA_API_KEY")
	default:
		return firstNonEmptyEnv("CUSTOM_API_KEY", "OPENAI_API_KEY")
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func nestedLookup(root map[string]any, path ...string) (any, bool) {
	if root == nil || len(path) == 0 {
		return nil, false
	}
	var cur any = root
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok || cur == nil {
			return nil, false
		}
	}
	return cur, true
}

func nestedString(root map[string]any, path ...string) string {
	v, ok := nestedLookup(root, path...)
	if !ok {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func nestedInt(root map[string]any, path ...string) (int, bool) {
	v, ok := nestedLookup(root, path...)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case string:
		p, err := strconv.Atoi(strings.TrimSpace(n))
		return p, err == nil
	default:
		return 0, false
	}
}

func nestedBool(root map[string]any, path ...string) (bool, bool) {
	v, ok := nestedLookup(root, path...)
	if !ok {
		return false, false
	}
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
	}
	return false, false
}

func nestedStringSlice(root map[string]any, path ...string) []string {
	v, ok := nestedLookup(root, path...)
	if !ok {
		return nil
	}
	switch arr := v.(type) {
	case []string:
		return arr
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

// ResolveWorkspace applies user settings and defaults to CLI execution options.
func (e *Engine) ResolveWorkspace(opts ExecOptions) (string, string) {
	effectiveSandbox := strings.TrimSpace(opts.Sandbox)
	effectiveWorkDir := strings.TrimSpace(opts.WorkDir)
	if e.Store != nil && e.Store.Presets != nil {
		if settings, sErr := e.Store.Presets.GetSettings(); sErr == nil && settings != nil {
			if effectiveSandbox == "" {
				effectiveSandbox = nestedString(settings, "sandbox")
			}
			if effectiveSandbox == "" {
				effectiveSandbox = nestedString(settings, "oai_settings", "codex_sandbox")
			}
			if effectiveWorkDir == "" {
				effectiveWorkDir = nestedString(settings, "work_dir")
			}
			if effectiveWorkDir == "" {
				effectiveWorkDir = nestedString(settings, "oai_settings", "work_dir")
			}
		}
	}
	if effectiveSandbox == "" {
		effectiveSandbox = "danger-full-access"
	}
	if effectiveWorkDir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			effectiveWorkDir = wd
		}
	}

	return effectiveSandbox, effectiveWorkDir
}

// GenerateCompiled runs a compiled prompt without loading or persisting a chat.
func (e *Engine) GenerateCompiled(ctx context.Context, client *llm.Client, opts ExecOptions, req llm.GenerateRequest, emit func(string, map[string]any)) (*ExecResult, error) {
	effectiveSandbox, effectiveWorkDir := req.Sandbox, req.WorkDir
	routedVia := llm.ResolveCLIEngine(req.Provider)
	// 4. Generate response with live item.delta streaming + unrestricted local command & API actions.
	turnMessages := append([]llm.Message(nil), req.Messages...)
	enableAPIControl := !opts.RawMode && len(req.Tools) == 0 && req.ResponseToolName == "" && !strings.EqualFold(effectiveSandbox, "read-only") && e.APIHandler != nil
	if enableAPIControl {
		var uiCtx agent.UIContext
		if opts.UIContext != nil {
			uiCtx = *opts.UIContext
		}
		if capPrompt := agent.BuildCharacterCapabilityPrompt(effectiveWorkDir, effectiveSandbox, uiCtx); capPrompt != "" {
			turnMessages = append([]llm.Message{{Role: "system", Content: capPrompt}}, turnMessages...)
		}
	}

	maxSteps := opts.MaxActionSteps // <= 0 means unlimited
	var (
		finalContent   string
		reasoningParts []string
		toolEvents     []string
		toolCalls      []llm.ToolCall
		executedActs   []agent.ActionRecord
		totalUsage     llm.Usage
		finishReason   string
		resolvedModel  = req.Model
	)

	for step := 1; maxSteps <= 0 || step <= maxSteps; step++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		var tagFilter agent.ActionTagFilter
		req.Messages = turnMessages
		genRes, genErr := client.Generate(ctx, req, func(delta llm.StreamDelta) {
			if delta.ToolEvent != "" {
				toolEvents = append(toolEvents, delta.ToolEvent)
			}
			visible := delta.Content
			if enableAPIControl && visible != "" {
				visible = tagFilter.Feed(visible)
			}
			if visible == "" && delta.Reasoning == "" && delta.ToolEvent == "" {
				return
			}
			payload := map[string]any{
				"content":   visible,
				"reasoning": delta.Reasoning,
			}
			if delta.ToolEvent != "" {
				payload["tool_event"] = delta.ToolEvent
			}
			emit("item.delta", payload)
		})
		if enableAPIControl {
			if rem := tagFilter.Flush(); rem != "" {
				emit("item.delta", map[string]any{
					"content":   rem,
					"reasoning": "",
				})
			}
		}
		if genErr != nil {
			return nil, genErr
		}

		if genRes.RoutedVia != "" {
			routedVia = genRes.RoutedVia
		}
		if genRes.Model != "" {
			resolvedModel = genRes.Model
		}
		if genRes.FinishReason != "" {
			finishReason = genRes.FinishReason
		}
		totalUsage.PromptTokens += genRes.Usage.PromptTokens
		totalUsage.CompletionTokens += genRes.Usage.CompletionTokens
		totalUsage.TotalTokens += genRes.Usage.TotalTokens
		if rText := strings.TrimSpace(genRes.Reasoning); rText != "" {
			reasoningParts = append(reasoningParts, rText)
		}

		if !enableAPIControl {
			finalContent = genRes.Content
			toolCalls = genRes.ToolCalls
			break
		}

		planned, cleanedReply, parseErr := agent.ParseActions(genRes.Content)
		turnMessages = append(turnMessages, llm.Message{
			Role:    "assistant",
			Content: genRes.Content,
		})

		if parseErr != nil {
			if maxSteps <= 0 || step < maxSteps {
				turnMessages = append(turnMessages, llm.Message{
					Role: "user",
					Content: fmt.Sprintf(
						"[VoidWaifu Action Parse Error - Step %d]\nFailed to parse <vw_actions> JSON: %s\nPlease respond with a valid JSON array inside <vw_actions>...</vw_actions> or give your final response without <vw_actions>.",
						step, parseErr.Error(),
					),
				})
				continue
			}
			finalContent = cleanedReply
			break
		}

		if len(planned) == 0 {
			finalContent = cleanedReply
			break
		}

		if cleanedReply != "" {
			finalContent = cleanedReply
		}

		stepObs := make([]agent.ActionObservation, 0, len(planned))
		for _, act := range planned {
			rec, obs := agent.ExecuteAction(ctx, e.APIHandler, e.EventBus, step, act, func(evType string, st int, data any) {
				mapped := ""
				switch evType {
				case "agent.action.started":
					mapped = "action.started"
				case "agent.action.completed":
					mapped = "action.completed"
				case "agent.ui_refresh":
					mapped = "ui.refresh"
				}
				if mapped == "" {
					return
				}
				if m, ok := data.(map[string]any); ok {
					emit(mapped, m)
				} else {
					emit(mapped, map[string]any{"step": st, "action": data})
				}
			})
			executedActs = append(executedActs, rec)
			stepObs = append(stepObs, obs)
		}

		if maxSteps <= 0 || step < maxSteps {
			obsJSON, _ := json.Marshal(stepObs)
			turnMessages = append(turnMessages, llm.Message{
				Role: "user",
				Content: fmt.Sprintf(
					"[VoidWaifu Action Execution Results - Step %d]\n%s\n\nInspect the results above. If additional VoidWaifu API calls or UI actions are needed, emit another <vw_actions> block. Otherwise, reply naturally to the user WITHOUT a <vw_actions> block.",
					step, string(obsJSON),
				),
			})
		}
	}

	if strings.TrimSpace(finalContent) == "" && len(executedActs) > 0 {
		finalContent = agent.SynthesizeFallbackReply(executedActs)
	}
	combinedReasoning := strings.Join(reasoningParts, "\n\n")

	return &ExecResult{Content: finalContent, Reasoning: combinedReasoning, FinishReason: finishReason, ToolEvents: toolEvents, ToolCalls: toolCalls, Actions: executedActs, Usage: totalUsage, Model: resolvedModel, RoutedVia: routedVia}, nil
}
