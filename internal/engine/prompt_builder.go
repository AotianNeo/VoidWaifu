package engine

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
)

var (
	macroCommentRe = regexp.MustCompile(`(?s)\{\{//.*?\}\}`)
	macroTrimRe    = regexp.MustCompile(`[ \t\r\n]*\{\{\s*(?i:trim)\s*\}\}[ \t\r\n]*`)
	macroVarOpRe   = regexp.MustCompile(`(?s)\{\{\s*(?i:(setvar|addvar|getvar|setglobalvar|getglobalvar))\s*::\s*([^:}]+?)(?:::(.*?))?\}\}`)
	macroChoiceRe  = regexp.MustCompile(`(?s)\{\{\s*(?i:(random|pick))\s*(?:::|:)\s*(.*?)\}\}`)
	macroBraceRe   = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_]+)\s*\}\}`)
	macroAngleRe   = regexp.MustCompile(`(?i)<(USER|BOT)>`)
)

const defaultMainPrompt = "Write {{char}}'s next reply in a fictional chat between {{char}} and {{user}}."

var defaultPromptOrder = []string{
	"main",
	"worldInfoBefore",
	"personaDescription",
	"charDescription",
	"charPersonality",
	"scenario",
	"enhanceDefinitions",
	"nsfw",
	"worldInfoAfter",
	"dialogueExamples",
	"chatHistory",
	"jailbreak",
}

// EstimateTokens provides a fast heuristic token count accounting for CJK (~1.5 chars/token)
// versus ASCII (~4 chars/token) text.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	var cjkCount, nonASCIICount, asciiCount int
	for _, r := range text {
		switch {
		case isCJKRune(r):
			cjkCount++
		case r > unicode.MaxASCII:
			nonASCIICount++
		default:
			asciiCount++
		}
	}
	est := float64(cjkCount)/1.5 + float64(nonASCIICount)/2.0 + float64(asciiCount)/4.0
	tokens := int(math.Ceil(est))
	if tokens < 1 {
		return 1
	}
	return tokens
}

func isCJKRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || // CJK Unified Ideographs
		(r >= 0x3400 && r <= 0x4DBF) || // CJK Extension A
		(r >= 0x3000 && r <= 0x30FF) || // CJK Punctuation, Hiragana, Katakana
		(r >= 0xAC00 && r <= 0xD7AF) || // Hangul Syllables
		(r >= 0xFF00 && r <= 0xFFEF) || // Halfwidth & Fullwidth Forms
		(r >= 0x20000 && r <= 0x2A6DF) // CJK Extension B
}

func estimateMessageTokens(m llm.Message) int {
	return EstimateTokens(m.Content) + EstimateTokens(m.Name) + 4
}

// ExpandMacros replaces SillyTavern template macros case-insensitively:
// {{// comments}}, {{setvar::k::v}}, {{addvar::k::v}}, {{getvar::k}}, {{random::a::b}}, {{pick::a::b}},
// {{trim}}, {{noop}}, {{char}}, {{user}}, {{persona}}, {{description}}, {{personality}}, {{scenario}},
// {{lastUserMessage}}, {{lastCharMessage}}, {{time}}, {{date}}, {{weekday}}, {{isotime}}, {{isodate}},
// <USER>, and <BOT>.
func ExpandMacros(text string, vars map[string]string) string {
	if text == "" {
		return ""
	}
	return expandMacrosWithState(text, vars, nil)
}

func expandMacrosWithState(text string, vars map[string]string, stateVars map[string]string) string {
	if text == "" {
		return ""
	}
	// Strip SillyTavern {{// ...}} comment blocks first so preset commentary never leaks to upstream classifiers.
	out := macroCommentRe.ReplaceAllString(text, "")
	if stateVars == nil {
		stateVars = make(map[string]string)
	}

	out = macroVarOpRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := macroVarOpRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return ""
		}
		op := strings.ToLower(strings.TrimSpace(sub[1]))
		key := strings.TrimSpace(sub[2])
		val := ""
		if len(sub) >= 4 {
			val = sub[3]
		}
		switch op {
		case "setvar", "setglobalvar":
			stateVars[key] = val
			return ""
		case "addvar":
			prev := stateVars[key]
			if a, err1 := strconv.ParseFloat(strings.TrimSpace(prev), 64); err1 == nil {
				if b, err2 := strconv.ParseFloat(strings.TrimSpace(val), 64); err2 == nil {
					sum := a + b
					if sum == math.Trunc(sum) {
						stateVars[key] = strconv.FormatInt(int64(sum), 10)
					} else {
						stateVars[key] = strconv.FormatFloat(sum, 'f', -1, 64)
					}
					return ""
				}
			}
			stateVars[key] = prev + val
			return ""
		case "getvar", "getglobalvar":
			return stateVars[key]
		default:
			return ""
		}
	})

	out = macroChoiceRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := macroChoiceRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return ""
		}
		rawOpts := sub[2]
		var opts []string
		if strings.Contains(rawOpts, "::") {
			opts = strings.Split(rawOpts, "::")
		} else {
			opts = strings.Split(rawOpts, ",")
		}
		cleaned := make([]string, 0, len(opts))
		for _, o := range opts {
			cleaned = append(cleaned, strings.TrimSpace(o))
		}
		if len(cleaned) == 0 {
			return ""
		}
		// Deterministic pick across prompt sections within the turn based on length/time seed
		idx := int(uint64(time.Now().UnixNano()) % uint64(len(cleaned)))
		if strings.EqualFold(strings.TrimSpace(sub[1]), "pick") {
			var h uint32 = 2166136261
			for i := 0; i < len(match); i++ {
				h ^= uint32(match[i])
				h *= 16777619
			}
			idx = int(h % uint32(len(cleaned)))
		}
		return cleaned[idx]
	})

	now := time.Now()
	lookup := map[string]string{
		"time":    now.Format("3:04 PM"),
		"date":    now.Format("January 2, 2006"),
		"weekday": now.Weekday().String(),
		"isotime": now.Format("15:04"),
		"isodate": now.Format("2006-01-02"),
		"noop":    "",
	}
	for k, v := range vars {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower != "" {
			lookup[lower] = v
		}
	}

	out = macroBraceRe.ReplaceAllStringFunc(out, func(match string) string {
		sub := macroBraceRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		key := strings.ToLower(sub[1])
		if val, ok := lookup[key]; ok {
			return val
		}
		return match
	})

	out = macroTrimRe.ReplaceAllString(out, "")

	out = macroAngleRe.ReplaceAllStringFunc(out, func(match string) string {
		upper := strings.ToUpper(match)
		switch upper {
		case "<USER>":
			if val, ok := lookup["user"]; ok {
				return val
			}
		case "<BOT>":
			if val, ok := lookup["char"]; ok {
				return val
			}
		}
		return match
	})

	return out
}

// SillyTavern extension prompt positions.
const (
	ExtPromptNone         = -1
	ExtPromptInPrompt     = 0
	ExtPromptInChat       = 1
	ExtPromptBeforePrompt = 2
)

func orderedExtensionKeys(prompts map[string]ExtensionPrompt) []string {
	keys := make([]string, 0, len(prompts))
	for key := range prompts {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if prompts[a].Order != prompts[b].Order {
			return prompts[a].Order < prompts[b].Order
		}
		return a < b
	})
	return keys
}

type depthInjection struct {
	Depth   int
	Order   int
	Seq     int
	Message llm.Message
}

// BuildPrompt compiles SillyTavern character cards, presets, prompt order, World Info entries,
// depth injections, and token-budgeted chat history into provider-neutral LLM messages.
func BuildPrompt(req PromptBuildRequest) *PromptBuildResult {
	if req.RawMode {
		result := &PromptBuildResult{MaxContext: req.MaxContext, MaxTokens: req.MaxTokens, Messages: make([]llm.Message, 0, len(req.RawMessages)+1)}
		if req.SystemPrompt != "" {
			result.Messages = append(result.Messages, llm.Message{Role: "system", Content: req.SystemPrompt})
		}
		result.Messages = append(result.Messages, req.RawMessages...)
		for _, msg := range result.Messages {
			result.EstimatedTokens += estimateMessageTokens(msg)
		}
		return result
	}
	if req.ChatOverride != nil {
		req.History = req.ChatOverride
	}
	maxContext := req.MaxContext
	if maxContext <= 0 && req.Preset != nil && req.Preset.MaxContext > 0 {
		maxContext = req.Preset.MaxContext
	}
	if maxContext <= 0 {
		maxContext = 8192
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 && req.Preset != nil && req.Preset.MaxTokens > 0 {
		maxTokens = req.Preset.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = 512
	}
	if maxTokens >= maxContext {
		maxTokens = maxContext / 4
		if maxTokens < 64 {
			maxTokens = 64
		}
	}

	charName := "Assistant"
	if req.Character != nil && strings.TrimSpace(req.Character.Name) != "" {
		charName = strings.TrimSpace(req.Character.Name)
	}
	userName := strings.TrimSpace(req.UserName)
	if userName == "" {
		userName = "User"
	}

	lastUserMsg, lastCharMsg := extractLastMessages(req.History, req.UserMessage)

	baseVars := map[string]string{
		"char":            charName,
		"user":            userName,
		"persona":         req.Persona,
		"lastusermessage": lastUserMsg,
		"lastcharmessage": lastCharMsg,
	}

	var descExpanded, persExpanded, scenExpanded string
	if req.Character != nil {
		descExpanded = ExpandMacros(req.Character.Description, baseVars)
		persExpanded = ExpandMacros(req.Character.Personality, baseVars)
		scenExpanded = ExpandMacros(req.Character.Scenario, baseVars)
	}
	personaExpanded := ExpandMacros(req.Persona, baseVars)

	vars := map[string]string{
		"char":            charName,
		"user":            userName,
		"persona":         personaExpanded,
		"description":     descExpanded,
		"personality":     persExpanded,
		"scenario":        scenExpanded,
		"lastusermessage": lastUserMsg,
		"lastcharmessage": lastCharMsg,
	}

	turnStateVars := make(map[string]string)
	expandTurn := func(s string) string {
		return expandMacrosWithState(s, vars, turnStateVars)
	}

	// 1. Scan World Info books against recent chat history + incoming user message.
	recentTexts := make([]string, 0, len(req.History)+1)
	for _, msg := range req.History {
		if strings.TrimSpace(msg.Mes) != "" {
			recentTexts = append(recentTexts, msg.Mes)
		}
	}
	if strings.TrimSpace(req.UserMessage) != "" {
		recentTexts = append(recentTexts, req.UserMessage)
	}

	var preHistory, inPrompt []llm.Message
	var injections []depthInjection
	var injSeq int
	var scanTexts []string
	for _, key := range orderedExtensionKeys(req.ExtensionPrompts) {
		ep := req.ExtensionPrompts[key]
		if ep.Position == ExtPromptNone || strings.TrimSpace(ep.Value) == "" {
			continue
		}
		expanded := strings.TrimSpace(ExpandMacros(ep.Value, vars))
		if expanded == "" {
			continue
		}
		if ep.Scan {
			scanTexts = append(scanTexts, expanded)
		}
		msg := llm.Message{Role: extensionPromptRole(ep.Role), Content: expanded}
		switch ep.Position {
		case ExtPromptBeforePrompt:
			preHistory = append(preHistory, msg)
		case ExtPromptInPrompt:
			inPrompt = append(inPrompt, msg)
		case ExtPromptInChat:
			depth := ep.Depth
			if depth < 0 {
				depth = 4
			}
			injSeq++
			injections = append(injections, depthInjection{
				Depth: depth, Order: ep.Order, Seq: injSeq, Message: msg,
			})
		}
	}
	// ScanWorldInfo counts messages, so append scan text to the newest
	// message without displacing chat history at any book or entry depth.
	if len(scanTexts) > 0 {
		if len(recentTexts) == 0 {
			recentTexts = append(recentTexts, strings.Join(scanTexts, "\n"))
		} else {
			recentTexts[len(recentTexts)-1] += "\n" + strings.Join(scanTexts, "\n")
		}
	}

	scanDepth := req.WorldScanDepth
	if scanDepth <= 0 {
		scanDepth = 4
	}
	wiBudget := req.WorldTokenBudget
	if wiBudget <= 0 {
		wiBudget = maxContext / 4
		if wiBudget < 512 {
			wiBudget = 512
		}
	}

	var matchedWorlds []compat.WorldScanMatch
	if !req.SkipWorldInfo && len(req.Worlds) > 0 {
		matchedWorlds = compat.ScanWorldInfo(req.Worlds, recentTexts, compat.WorldScanOptions{
			ScanDepth:       scanDepth,
			TokenBudget:     wiBudget,
			CaseSensitive:   req.WorldCaseSens,
			MatchWholeWords: req.WorldWholeWords,
		})
	}
	if matchedWorlds == nil {
		matchedWorlds = []compat.WorldScanMatch{}
	}

	var (
		wiBeforeParts []string
		wiAfterParts  []string
		wiANTopParts  []string
		wiANBotParts  []string
		wiEMTopParts  []string
		wiEMBotParts  []string
	)

	for _, match := range matchedWorlds {
		if match.Entry == nil {
			continue
		}
		expanded := strings.TrimSpace(ExpandMacros(match.Entry.Content, vars))
		if expanded == "" {
			continue
		}
		switch match.Entry.Position {
		case compat.WorldPositionBeforeChar:
			wiBeforeParts = append(wiBeforeParts, expanded)
		case compat.WorldPositionAfterChar:
			wiAfterParts = append(wiAfterParts, expanded)
		case compat.WorldPositionANTop:
			wiANTopParts = append(wiANTopParts, expanded)
		case compat.WorldPositionANBottom:
			wiANBotParts = append(wiANBotParts, expanded)
		case compat.WorldPositionAtDepth:
			injSeq++
			depth := match.Entry.Depth
			if depth < 0 {
				depth = 0
			}
			injections = append(injections, depthInjection{
				Depth: depth,
				Order: match.Entry.Order,
				Seq:   injSeq,
				Message: llm.Message{
					Role:    worldInfoRole(match.Entry.Role),
					Content: expanded,
				},
			})
		case compat.WorldPositionEMTop:
			wiEMTopParts = append(wiEMTopParts, expanded)
		case compat.WorldPositionEMBottom:
			wiEMBotParts = append(wiEMBotParts, expanded)
		default:
			wiBeforeParts = append(wiBeforeParts, expanded)
		}
	}

	wiFormat := "{0}"
	if req.Preset != nil && strings.TrimSpace(req.Preset.WIFormat) != "" {
		wiFormat = req.Preset.WIFormat
	}
	wiBeforeText := formatWithPlaceholder(wiFormat, strings.Join(wiBeforeParts, "\n"), vars)
	wiAfterText := formatWithPlaceholder(wiFormat, strings.Join(wiAfterParts, "\n"), vars)
	wiEMTopText := formatWithPlaceholder(wiFormat, strings.Join(wiEMTopParts, "\n"), vars)
	wiEMBotText := formatWithPlaceholder(wiFormat, strings.Join(wiEMBotParts, "\n"), vars)

	// Author's Note + AN-top / AN-bottom World Info entries injected at AuthorNoteDepth (default 4).
	var anCombined []string
	anCombined = append(anCombined, wiANTopParts...)
	if strings.TrimSpace(req.AuthorNote) != "" {
		anCombined = append(anCombined, strings.TrimSpace(ExpandMacros(req.AuthorNote, vars)))
	}
	anCombined = append(anCombined, wiANBotParts...)
	if len(anCombined) > 0 {
		anDepth := req.AuthorNoteDepth
		if anDepth <= 0 {
			anDepth = 4
		}
		injSeq++
		injections = append(injections, depthInjection{
			Depth: anDepth,
			Order: 0,
			Seq:   injSeq,
			Message: llm.Message{
				Role:    "system",
				Content: strings.Join(anCombined, "\n"),
			},
		})
	}

	// Precompute marker block contents.
	personalityText := ""
	if strings.TrimSpace(persExpanded) != "" {
		pf := "{{personality}}"
		if req.Preset != nil && strings.TrimSpace(req.Preset.PersonalityFormat) != "" {
			pf = req.Preset.PersonalityFormat
		}
		personalityText = strings.TrimSpace(ExpandMacros(pf, vars))
	}

	scenarioText := ""
	if strings.TrimSpace(scenExpanded) != "" {
		sf := "{{scenario}}"
		if req.Preset != nil && strings.TrimSpace(req.Preset.ScenarioFormat) != "" {
			sf = req.Preset.ScenarioFormat
		}
		scenarioText = strings.TrimSpace(ExpandMacros(sf, vars))
	}

	exampleMsgs := buildDialogueExamples(req.Character, vars)

	// Index preset prompts by identifier.
	promptByID := make(map[string]compat.PromptItem)
	if req.Preset != nil {
		for _, item := range req.Preset.Prompts {
			if item.Identifier != "" {
				promptByID[item.Identifier] = item
			}
		}
	}

	// Determine effective prompt order.
	orderList := resolvePromptOrder(req.Preset)

	var (
		postHistory []llm.Message
		seenHistory bool
	)

	appendSlot := func(msgs ...llm.Message) {
		for _, m := range msgs {
			if strings.TrimSpace(m.Content) == "" {
				continue
			}
			if !seenHistory {
				preHistory = append(preHistory, m)
			} else {
				postHistory = append(postHistory, m)
			}
		}
	}

	for _, entry := range orderList {
		if !entry.enabled {
			continue
		}
		id := entry.identifier
		item, hasItem := promptByID[id]

		// Preset prompt configured for in-chat depth injection (injection_position == 1).
		if hasItem && !item.Marker && item.InjectionPosition == 1 {
			content := strings.TrimSpace(expandTurn(item.Content))
			if content != "" {
				depth := item.InjectionDepth
				if depth < 0 {
					depth = 0
				}
				injSeq++
				injections = append(injections, depthInjection{
					Depth: depth,
					Order: item.InjectionOrder,
					Seq:   injSeq,
					Message: llm.Message{
						Role:    normalizePromptRole(item.Role),
						Content: content,
					},
				})
			}
			continue
		}

		switch id {
		case "chatHistory":
			seenHistory = true
		case "main":
			raw := defaultMainPrompt
			role := "system"
			if hasItem {
				raw = item.Content
				role = normalizePromptRole(item.Role)
			}
			raw = applyCharacterOverride(raw, characterSystemPrompt(req.Character))
			content := strings.TrimSpace(expandTurn(raw))
			if content != "" {
				appendSlot(llm.Message{Role: role, Content: content})
			}
		case "worldInfoBefore":
			if wiBeforeText != "" {
				appendSlot(llm.Message{Role: "system", Content: wiBeforeText})
			}
		case "personaDescription":
			if strings.TrimSpace(personaExpanded) != "" {
				appendSlot(llm.Message{Role: "system", Content: strings.TrimSpace(personaExpanded)})
			}
		case "charDescription":
			if strings.TrimSpace(descExpanded) != "" {
				appendSlot(llm.Message{Role: "system", Content: strings.TrimSpace(descExpanded)})
			}
		case "charPersonality":
			if personalityText != "" {
				appendSlot(llm.Message{Role: "system", Content: personalityText})
			}
		case "scenario":
			if scenarioText != "" {
				appendSlot(llm.Message{Role: "system", Content: scenarioText})
			}
		case "worldInfoAfter":
			if wiAfterText != "" {
				appendSlot(llm.Message{Role: "system", Content: wiAfterText})
			}
		case "dialogueExamples":
			if wiEMTopText != "" {
				appendSlot(llm.Message{Role: "system", Content: wiEMTopText})
			}
			appendSlot(exampleMsgs...)
			if wiEMBotText != "" {
				appendSlot(llm.Message{Role: "system", Content: wiEMBotText})
			}
		case "jailbreak":
			raw := ""
			role := "system"
			if hasItem {
				raw = item.Content
				role = normalizePromptRole(item.Role)
			}
			raw = applyCharacterOverride(raw, characterPostHistory(req.Character))
			content := strings.TrimSpace(expandTurn(raw))
			if content != "" {
				appendSlot(llm.Message{Role: role, Content: content})
			}
		case "nsfw", "enhanceDefinitions":
			if hasItem {
				content := strings.TrimSpace(expandTurn(item.Content))
				if content != "" {
					appendSlot(llm.Message{
						Role:    normalizePromptRole(item.Role),
						Content: content,
					})
				}
			}
		default:
			// Custom enabled prompt items from preset.
			if hasItem && !item.Marker {
				content := strings.TrimSpace(expandTurn(item.Content))
				if content != "" {
					appendSlot(llm.Message{
						Role:    normalizePromptRole(item.Role),
						Content: content,
					})
				}
			}
		}
	}

	preHistory = append(preHistory, inPrompt...)

	// Build candidate chat history messages.
	historyMsgs := make([]llm.Message, 0, len(req.History)+1)
	for _, h := range req.History {
		content := ExpandMacros(h.Mes, vars)
		if strings.TrimSpace(content) == "" {
			continue
		}
		role := "assistant"
		if h.IsSystem {
			role = "system"
		} else if h.IsUser {
			role = "user"
		}
		historyMsgs = append(historyMsgs, llm.Message{
			Role:    role,
			Content: content,
		})
	}
	if strings.TrimSpace(req.UserMessage) != "" {
		historyMsgs = append(historyMsgs, llm.Message{
			Role:    "user",
			Content: ExpandMacros(req.UserMessage, vars),
		})
	}

	// Compute fixed token cost of non-history prompt sections + depth injections.
	fixedTokens := 0
	for _, m := range preHistory {
		fixedTokens += estimateMessageTokens(m)
	}
	for _, m := range postHistory {
		fixedTokens += estimateMessageTokens(m)
	}
	for _, inj := range injections {
		fixedTokens += estimateMessageTokens(inj.Message)
	}

	budgetForPrompt := maxContext - maxTokens
	availableHistoryTokens := budgetForPrompt - fixedTokens

	// Keep newest chat history messages within token budget (always retaining the newest message if any).
	keptReversed := make([]llm.Message, 0, len(historyMsgs))
	usedHistoryTokens := 0
	for i := len(historyMsgs) - 1; i >= 0; i-- {
		msgTokens := estimateMessageTokens(historyMsgs[i])
		if len(keptReversed) == 0 {
			keptReversed = append(keptReversed, historyMsgs[i])
			usedHistoryTokens += msgTokens
			continue
		}
		if availableHistoryTokens > 0 && usedHistoryTokens+msgTokens <= availableHistoryTokens {
			keptReversed = append(keptReversed, historyMsgs[i])
			usedHistoryTokens += msgTokens
		} else {
			break
		}
	}

	// Reverse keptReversed back to chronological order.
	keptHistory := make([]llm.Message, len(keptReversed))
	for i := range keptReversed {
		keptHistory[len(keptReversed)-1-i] = keptReversed[i]
	}
	droppedHistory := len(historyMsgs) - len(keptHistory)

	// Merge in-chat depth injections into keptHistory.
	mergedHistory := mergeDepthInjections(keptHistory, injections)

	// Final message assembly.
	finalMessages := make([]llm.Message, 0, len(preHistory)+len(mergedHistory)+len(postHistory)+1)
	finalMessages = append(finalMessages, preHistory...)
	finalMessages = append(finalMessages, mergedHistory...)
	finalMessages = append(finalMessages, postHistory...)
	if req.Preset != nil && strings.TrimSpace(req.Preset.AssistantPrefill) != "" {
		prefill := strings.TrimSpace(expandTurn(req.Preset.AssistantPrefill))
		if prefill != "" && (len(finalMessages) == 0 || finalMessages[len(finalMessages)-1].Role != "assistant") {
			finalMessages = append(finalMessages, llm.Message{
				Role:    "assistant",
				Content: prefill,
			})
		}
	}

	totalEstimated := 0
	for _, m := range finalMessages {
		totalEstimated += estimateMessageTokens(m)
	}

	return &PromptBuildResult{
		Messages:        finalMessages,
		MatchedWorlds:   matchedWorlds,
		EstimatedTokens: totalEstimated,
		DroppedHistory:  droppedHistory,
		MaxContext:      maxContext,
		MaxTokens:       maxTokens,
		HistoryIncluded: len(keptHistory),
	}
}

type resolvedOrderEntry struct {
	identifier string
	enabled    bool
}

func resolvePromptOrder(preset *compat.OpenAIPreset) []resolvedOrderEntry {
	if preset != nil && len(preset.PromptOrder) > 0 {
		var chosen *compat.PromptOrderGroup
		for i := range preset.PromptOrder {
			if preset.PromptOrder[i].CharacterID == 100001 && len(preset.PromptOrder[i].Order) > 0 {
				chosen = &preset.PromptOrder[i]
				break
			}
		}
		if chosen == nil {
			for i := range preset.PromptOrder {
				if preset.PromptOrder[i].CharacterID == 100000 && len(preset.PromptOrder[i].Order) > 0 {
					chosen = &preset.PromptOrder[i]
					break
				}
			}
		}
		if chosen == nil {
			for i := len(preset.PromptOrder) - 1; i >= 0; i-- {
				if len(preset.PromptOrder[i].Order) > 0 {
					chosen = &preset.PromptOrder[i]
					break
				}
			}
		}
		if chosen != nil && len(chosen.Order) > 0 {
			out := make([]resolvedOrderEntry, 0, len(chosen.Order))
			for _, item := range chosen.Order {
				out = append(out, resolvedOrderEntry{
					identifier: item.Identifier,
					enabled:    item.Enabled,
				})
			}
			return out
		}
	}

	seen := make(map[string]struct{}, len(defaultPromptOrder))
	out := make([]resolvedOrderEntry, 0, len(defaultPromptOrder))
	for _, id := range defaultPromptOrder {
		seen[id] = struct{}{}
		enabled := id != "enhanceDefinitions"
		out = append(out, resolvedOrderEntry{
			identifier: id,
			enabled:    enabled,
		})
	}
	if preset != nil {
		for _, item := range preset.Prompts {
			if item.Identifier == "" {
				continue
			}
			if _, ok := seen[item.Identifier]; ok {
				continue
			}
			enabled := item.Enabled == nil || *item.Enabled
			out = append(out, resolvedOrderEntry{
				identifier: item.Identifier,
				enabled:    enabled,
			})
		}
	}
	return out
}

func mergeDepthInjections(history []llm.Message, injections []depthInjection) []llm.Message {
	if len(injections) == 0 {
		return history
	}

	// Bucket injections by target insertion index in [0, len(history)].
	buckets := make(map[int][]depthInjection)
	for _, inj := range injections {
		idx := len(history) - inj.Depth
		if idx < 0 {
			idx = 0
		}
		if idx > len(history) {
			idx = len(history)
		}
		buckets[idx] = append(buckets[idx], inj)
	}

	for idx := range buckets {
		sort.SliceStable(buckets[idx], func(i, j int) bool {
			if buckets[idx][i].Order != buckets[idx][j].Order {
				return buckets[idx][i].Order < buckets[idx][j].Order
			}
			return buckets[idx][i].Seq < buckets[idx][j].Seq
		})
	}

	out := make([]llm.Message, 0, len(history)+len(injections))
	for i := 0; i <= len(history); i++ {
		if group, ok := buckets[i]; ok {
			for _, inj := range group {
				out = append(out, inj.Message)
			}
		}
		if i < len(history) {
			out = append(out, history[i])
		}
	}
	return out
}

func buildDialogueExamples(char *compat.CharacterCard, vars map[string]string) []llm.Message {
	if char == nil || strings.TrimSpace(char.MesExample) == "" {
		return nil
	}
	raw := strings.TrimSpace(ExpandMacros(char.MesExample, vars))
	if raw == "" {
		return nil
	}

	blocks := strings.Split(raw, "<START>")
	msgs := make([]llm.Message, 0, len(blocks))
	for _, b := range blocks {
		trimmed := strings.TrimSpace(b)
		if trimmed == "" {
			continue
		}
		msgs = append(msgs, llm.Message{
			Role:    "system",
			Name:    "example_dialogue",
			Content: trimmed,
		})
	}
	return msgs
}

func extractLastMessages(history []compat.ChatMessage, incomingUser string) (lastUser string, lastChar string) {
	if strings.TrimSpace(incomingUser) != "" {
		lastUser = incomingUser
	}
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.IsSystem || strings.TrimSpace(m.Mes) == "" {
			continue
		}
		if m.IsUser && lastUser == "" {
			lastUser = m.Mes
		} else if !m.IsUser && lastChar == "" {
			lastChar = m.Mes
		}
		if lastUser != "" && lastChar != "" {
			break
		}
	}
	return lastUser, lastChar
}

func worldInfoRole(role *int) string {
	if role == nil {
		return "system"
	}
	return extensionPromptRole(*role)
}

func extensionPromptRole(role int) string {
	switch role {
	case 1:
		return "user"
	case 2:
		return "assistant"
	default:
		return "system"
	}
}

func normalizePromptRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "user"
	case "assistant":
		return "assistant"
	default:
		return "system"
	}
}

func formatWithPlaceholder(format, content string, vars map[string]string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if strings.Contains(format, "{0}") {
		return strings.TrimSpace(ExpandMacros(strings.ReplaceAll(format, "{0}", content), vars))
	}
	return content
}

func characterSystemPrompt(char *compat.CharacterCard) string {
	if char == nil {
		return ""
	}
	return strings.TrimSpace(char.SystemPrompt)
}

func characterPostHistory(char *compat.CharacterCard) string {
	if char == nil {
		return ""
	}
	return strings.TrimSpace(char.PostHistoryInstr)
}

func applyCharacterOverride(presetText, charOverride string) string {
	if charOverride == "" {
		return presetText
	}
	if strings.Contains(strings.ToLower(charOverride), "{{original}}") {
		re := regexp.MustCompile(`(?i)\{\{original\}\}`)
		return re.ReplaceAllString(charOverride, presetText)
	}
	return charOverride
}
