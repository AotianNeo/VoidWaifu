package multiagent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
)

// allowedCLIBinaries is the strict security allow-list of external CLI agent engines.
// Arbitrary paths, shell commands, or unlisted executables are never permitted.
var allowedCLIBinaries = map[AgentDriver]string{
	DriverCodex:  "codex",
	DriverClaude: "claude",
	DriverGrok:   "grok",
	DriverAgy:    "agy",
}

// DetectAvailableDrivers probes PATH for the allow-listed CLI agent binaries (`codex`, `claude`,
// `grok`, `agy`) and reports `llm` as available whenever at least `codex` or `claude` is installed.
func DetectAvailableDrivers() map[AgentDriver]bool {
	avail := map[AgentDriver]bool{
		DriverLLM:    false,
		DriverCodex:  false,
		DriverClaude: false,
		DriverGrok:   false,
		DriverAgy:    false,
	}
	for driver, binName := range allowedCLIBinaries {
		if _, err := exec.LookPath(binName); err == nil {
			avail[driver] = true
		}
	}
	avail[DriverLLM] = avail[DriverCodex] || avail[DriverClaude]
	return avail
}

// ValidateDriverBinaryName verifies that an optional binary override strictly matches
// the hardcoded allow-list entry for the given CLI driver without path separators or flags.
func ValidateDriverBinaryName(driver AgentDriver, requested string) (string, error) {
	norm := NormalizeDriver(driver)
	if norm == DriverLLM {
		if strings.TrimSpace(requested) != "" {
			return "", errors.New("binary override is not supported for the llm driver")
		}
		return "", nil
	}
	expected, ok := allowedCLIBinaries[norm]
	if !ok {
		return "", fmt.Errorf("unsupported agent driver: %q", driver)
	}
	trimmed := strings.TrimSpace(requested)
	if trimmed == "" {
		return expected, nil
	}
	if trimmed != expected {
		return "", fmt.Errorf("binary %q is not allowed for driver %q (permitted: %q)", trimmed, norm, expected)
	}
	return expected, nil
}

// driverToProvider maps a VoidWaifu AgentDriver to the provider identifier understood by internal/llm.
// All inference executes exclusively through CLI agent engines via engine.LLM.Generate.
func driverToProvider(driver AgentDriver, configuredProvider string) string {
	switch NormalizeDriver(driver) {
	case DriverCodex:
		return "codex"
	case DriverClaude:
		return "claude"
	case DriverGrok:
		return "grok"
	case DriverAgy:
		return "agy"
	default:
		return strings.TrimSpace(configuredProvider)
	}
}

type preparedTurnPrompt struct {
	Card         *compat.CharacterCard
	Preset       *compat.OpenAIPreset
	PresetName   string
	Built        *engine.PromptBuildResult
	MergedWorlds []string
	UserName     string
}

type driverTurnResult struct {
	Content    string
	Reasoning  string
	Model      string
	RoutedVia  string
	Usage      llm.Usage
	DurationMs int64
}

// compileAgentTurnPrompt builds a speaker-centric multi-agent prompt combining the speaking agent's
// character card (or synthesized persona), room briefing, room + agent World Info lorebooks,
// and speaker-attributed multi-agent transcript.
func compileAgentTurnPrompt(
	eng *engine.Engine,
	room *Room,
	speaker AgentParticipant,
	history []compat.ChatMessage,
	userName string,
	mode OrchestrationMode,
) *preparedTurnPrompt {
	userName = strings.TrimSpace(userName)
	if userName == "" {
		userName = "User"
	}

	// 1. Load SillyTavern character card if referenced, else synthesize one from agent metadata.
	var card *compat.CharacterCard
	if strings.TrimSpace(speaker.Character) != "" && eng != nil && eng.Store != nil && eng.Store.Characters != nil {
		if loaded, err := eng.Store.Characters.Get(speaker.Character); err == nil && loaded != nil {
			copied := *loaded
			card = &copied
		}
	}
	if card == nil {
		card = &compat.CharacterCard{
			Name:         speaker.Name,
			SystemPrompt: strings.TrimSpace(speaker.SystemPrompt),
		}
	} else {
		if strings.TrimSpace(speaker.Name) != "" {
			card.Name = strings.TrimSpace(speaker.Name)
		}
		if strings.TrimSpace(speaker.SystemPrompt) != "" {
			card.SystemPrompt = strings.TrimSpace(speaker.SystemPrompt)
		}
	}
	if strings.TrimSpace(card.Name) == "" {
		card.Name = "Agent"
	}

	// 2. Inject multi-agent room awareness briefing into card.Scenario.
	roomBriefing := buildRoomBriefing(room, speaker, userName, mode)
	if strings.TrimSpace(card.Scenario) != "" {
		card.Scenario = roomBriefing + "\n\n" + strings.TrimSpace(card.Scenario)
	} else {
		card.Scenario = roomBriefing
	}

	// 3. Resolve preset and merged room + agent World Info books.
	var (
		preset     *compat.OpenAIPreset
		presetName string
		worlds     []*compat.WorldInfoBook
	)
	mergedWorlds := mergeUniqueStrings(room.Worlds, speaker.Worlds)
	if eng != nil {
		preset, presetName = eng.ResolvePreset(speaker.Preset)
		worlds = eng.ResolveWorlds(card, mergedWorlds)
	}

	// 4. Transform multi-agent history so the speaking agent's own prior messages are assistant turns
	//    while all other participants' messages are clearly labeled incoming context.
	adaptedHistory := adaptHistoryForSpeaker(history, speaker, userName)

	starterPrompt := ""
	if len(adaptedHistory) == 0 {
		starterPrompt = fmt.Sprintf("[%s]: Begin the multi-agent discussion in %q.", userName, room.Name)
	}

	built := engine.BuildPrompt(engine.PromptBuildRequest{
		Character:   card,
		Preset:      preset,
		Worlds:      worlds,
		History:     adaptedHistory,
		UserMessage: starterPrompt,
		UserName:    userName,
	})

	return &preparedTurnPrompt{
		Card:         card,
		Preset:       preset,
		PresetName:   presetName,
		Built:        built,
		MergedWorlds: mergedWorlds,
		UserName:     userName,
	}
}

func buildRoomBriefing(room *Room, speaker AgentParticipant, userName string, mode OrchestrationMode) string {
	var b strings.Builder
	b.WriteString("[VoidWaifu Multi-Agent Room]\n")
	b.WriteString("Room: " + room.Name + "\n")
	if desc := strings.TrimSpace(room.Description); desc != "" {
		b.WriteString("Topic: " + desc + "\n")
	}
	b.WriteString("Orchestration Mode: " + string(mode) + "\n")
	b.WriteString(fmt.Sprintf("Your Identity: %s (driver: %s)\n", speaker.Name, NormalizeDriver(speaker.Driver)))
	b.WriteString("Other Participants:\n")
	b.WriteString(fmt.Sprintf("- %s (human)\n", userName))
	for _, peer := range room.Agents {
		if peer.ID == speaker.ID || !peer.Enabled {
			continue
		}
		line := fmt.Sprintf("- %s (driver: %s)", peer.Name, NormalizeDriver(peer.Driver))
		if hint := firstLineSnippet(peer.SystemPrompt, 120); hint != "" {
			line += " - " + hint
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("Multi-Agent Conversation Rules:\n")
	b.WriteString(fmt.Sprintf("- Speak solely as %s in your own voice and perspective.\n", speaker.Name))
	b.WriteString("- Engage directly with the other agents and the human: build on, question, refine, or challenge their points.\n")
	b.WriteString("- To direct a question or hand off to a specific peer, mention them with @Name.\n")
	b.WriteString(fmt.Sprintf("- Do NOT prefix your reply with \"[%s]:\" and do NOT write dialogue for other participants.", speaker.Name))
	return b.String()
}

func adaptHistoryForSpeaker(history []compat.ChatMessage, speaker AgentParticipant, defaultUserName string) []compat.ChatMessage {
	adapted := make([]compat.ChatMessage, 0, len(history))
	for _, msg := range history {
		if strings.TrimSpace(msg.Mes) == "" {
			continue
		}
		if msg.IsSystem {
			adapted = append(adapted, compat.ChatMessage{
				Name:     msg.Name,
				IsUser:   false,
				IsSystem: true,
				SendDate: msg.SendDate,
				Mes:      msg.Mes,
			})
			continue
		}
		if isMessageFromAgent(msg, speaker) {
			adapted = append(adapted, compat.ChatMessage{
				Name:     speaker.Name,
				IsUser:   false,
				IsSystem: false,
				SendDate: msg.SendDate,
				Mes:      msg.Mes,
			})
			continue
		}

		sender := strings.TrimSpace(msg.Name)
		if sender == "" {
			if msg.IsUser {
				sender = defaultUserName
			} else {
				sender = "Agent"
			}
		}
		adapted = append(adapted, compat.ChatMessage{
			Name:     sender,
			IsUser:   true,
			IsSystem: false,
			SendDate: msg.SendDate,
			Mes:      fmt.Sprintf("[%s]: %s", sender, msg.Mes),
		})
	}
	return adapted
}

func isMessageFromAgent(msg compat.ChatMessage, agent AgentParticipant) bool {
	if msg.IsUser || msg.IsSystem {
		return false
	}
	if msg.Extra != nil {
		if rawID, ok := msg.Extra["agent_id"].(string); ok && strings.TrimSpace(rawID) != "" {
			return strings.TrimSpace(rawID) == strings.TrimSpace(agent.ID)
		}
		if rawAvatar, ok := msg.Extra["character_avatar"].(string); ok && strings.TrimSpace(rawAvatar) != "" && strings.TrimSpace(agent.Character) != "" {
			if strings.EqualFold(strings.TrimSpace(rawAvatar), strings.TrimSpace(agent.Character)) {
				return true
			}
		}
	}
	if strings.TrimSpace(msg.Name) != "" && strings.TrimSpace(agent.Name) != "" {
		return strings.EqualFold(strings.TrimSpace(msg.Name), strings.TrimSpace(agent.Name))
	}
	return false
}

// executeAgentTurn executes any heterogeneous room participant cleanly through engine.LLM.Generate,
// which handles CLI agent routing (codex, claude, grok, agy), stdin prompt transport, env injection,
// and live streaming deltas uniformly.
func executeAgentTurn(
	ctx context.Context,
	eng *engine.Engine,
	speaker AgentParticipant,
	prepared *preparedTurnPrompt,
	opts RunOptions,
	onDelta func(llm.StreamDelta),
) (*driverTurnResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if eng == nil || eng.LLM == nil {
		return nil, errors.New("engine LLM client is not initialized")
	}

	driver := NormalizeDriver(speaker.Driver)
	if !IsValidDriver(driver) {
		return nil, fmt.Errorf("unsupported agent driver %q", speaker.Driver)
	}
	if _, err := ValidateDriverBinaryName(driver, speaker.Binary); err != nil {
		return nil, err
	}

	var (
		provider string
		baseURL  string
		model    string
		apiKey   string
	)

	if driver == DriverLLM {
		execOpts := engine.ExecOptions{
			Character: speaker.Character,
			Preset:    speaker.Preset,
			Worlds:    prepared.MergedWorlds,
			Provider:  firstNonEmpty(opts.ProviderOverride, speaker.Provider),
			Model:     firstNonEmpty(opts.ModelOverride, speaker.Model),
			BaseURL:   firstNonEmpty(opts.BaseURLOverride, speaker.BaseURL),
			APIKey:    opts.APIKeyOverride,
			UserName:  prepared.UserName,
		}
		provider, baseURL, model, apiKey = eng.ResolveConnection(execOpts, prepared.Preset)
	} else {
		mappedProvider := driverToProvider(driver, "")
		execOpts := engine.ExecOptions{
			Character: speaker.Character,
			Preset:    speaker.Preset,
			Worlds:    prepared.MergedWorlds,
			Provider:  mappedProvider,
			Model:     firstNonEmpty(opts.ModelOverride, speaker.Model),
			BaseURL:   firstNonEmpty(opts.BaseURLOverride, speaker.BaseURL),
			APIKey:    opts.APIKeyOverride,
			UserName:  prepared.UserName,
		}
		_, baseURL, _, apiKey = eng.ResolveConnection(execOpts, prepared.Preset)
		provider = mappedProvider
		// Leave model empty when unspecified on explicit CLI drivers so the CLI engine uses its own default model.
		model = firstNonEmpty(opts.ModelOverride, speaker.Model)
	}

	var temp, topP, freqPen, presPen *float64
	if prepared.Preset != nil {
		if prepared.Preset.Temperature > 0 {
			v := prepared.Preset.Temperature
			temp = &v
		}
		if prepared.Preset.TopP > 0 {
			v := prepared.Preset.TopP
			topP = &v
		}
		if prepared.Preset.FrequencyPenalty != 0 {
			v := prepared.Preset.FrequencyPenalty
			freqPen = &v
		}
		if prepared.Preset.PresencePenalty != 0 {
			v := prepared.Preset.PresencePenalty
			presPen = &v
		}
	}

	start := time.Now()
	genRes, err := eng.LLM.Generate(ctx, llm.GenerateRequest{
		Provider:         provider,
		BaseURL:          baseURL,
		APIKey:           apiKey,
		Model:            model,
		Messages:         prepared.Built.Messages,
		Temperature:      temp,
		TopP:             topP,
		MaxTokens:        prepared.Built.MaxTokens,
		FrequencyPenalty: freqPen,
		PresencePenalty:  presPen,
		Stream:           true,
		Sandbox:          opts.Sandbox,
		WorkDir:          opts.WorkDir,
	}, onDelta)
	if err != nil {
		return nil, err
	}

	resolvedModel := strings.TrimSpace(genRes.Model)
	if resolvedModel == "" {
		resolvedModel = model
	}
	if resolvedModel == "" {
		resolvedModel = string(driver)
	}

	durMs := genRes.DurationMs
	if durMs <= 0 {
		durMs = time.Since(start).Milliseconds()
	}

	return &driverTurnResult{
		Content:    stripLeadingSpeakerLabel(genRes.Content, speaker.Name),
		Reasoning:  strings.TrimSpace(genRes.Reasoning),
		Model:      resolvedModel,
		RoutedVia:  strings.TrimSpace(genRes.RoutedVia),
		Usage:      genRes.Usage,
		DurationMs: durMs,
	}, nil
}

// stripLeadingSpeakerLabel removes an accidental leading "[AgentName]: " or "[Assistant]: " prefix if echoed.
func stripLeadingSpeakerLabel(content, speakerName string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return ""
	}
	for _, label := range []string{strings.TrimSpace(speakerName), "Assistant"} {
		if label == "" {
			continue
		}
		prefix := "[" + label + "]:"
		if len(trimmed) >= len(prefix) && strings.EqualFold(trimmed[:len(prefix)], prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
		}
	}
	return trimmed
}

func mergeUniqueStrings(slices ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, sl := range slices {
		for _, item := range sl {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstLineSnippet(text string, maxRunes int) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexAny(trimmed, "\r\n"); idx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	runes := []rune(trimmed)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return trimmed
}
