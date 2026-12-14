package multiagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
)

const groupChatMaxLineBytes = 16 * 1024 * 1024

// Orchestrator is VoidWaifu's Multi-Agent Master Orchestration Engine.
// It manages SillyTavern-compatible rooms, serialized group JSONL persistence,
// speaker selection across heterogeneous agents, and live streaming multi-round execution.
type Orchestrator struct {
	engine *engine.Engine

	locksMu   sync.Mutex
	roomLocks map[string]*sync.Mutex
}

// NewOrchestrator constructs a multi-agent Orchestrator backed by an initialized VoidWaifu Engine.
func NewOrchestrator(eng *engine.Engine) *Orchestrator {
	return &Orchestrator{
		engine:    eng,
		roomLocks: make(map[string]*sync.Mutex),
	}
}

func (o *Orchestrator) ensureReady() error {
	if o == nil || o.engine == nil || o.engine.Store == nil || o.engine.Store.Dirs == nil {
		return errors.New("multiagent orchestrator is not initialized with a valid engine store")
	}
	return nil
}

func (o *Orchestrator) lockRoom(roomID string) func() {
	key := strings.ToLower(compat.SanitizeFilename(strings.TrimSpace(roomID)))
	if key == "" {
		key = "_default"
	}
	o.locksMu.Lock()
	mu, ok := o.roomLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		o.roomLocks[key] = mu
	}
	o.locksMu.Unlock()

	mu.Lock()
	return mu.Unlock
}

// storedRoomFile bridges VoidWaifu's Room schema with SillyTavern's native groups/*.json format.
type storedRoomFile struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Description    string             `json:"description,omitempty"`
	Mode           OrchestrationMode  `json:"mode,omitempty"`
	Members        []string           `json:"members"`
	Agents         []AgentParticipant `json:"voidwaifu_agents,omitempty"`
	Worlds         []string           `json:"worlds,omitempty"`
	ChatID         string             `json:"chat_id"`
	MaxAutoRounds  int                `json:"max_auto_rounds,omitempty"`
	AllowSelfReply bool               `json:"allow_self_reply,omitempty"`
	WorkDir        string             `json:"work_dir,omitempty"`
	Sandbox        string             `json:"sandbox,omitempty"`
	CreatedAt      string             `json:"created_at,omitempty"`
	UpdatedAt      string             `json:"updated_at,omitempty"`

	// SillyTavern native group compatibility fields.
	Chats              []string `json:"chats,omitempty"`
	DisabledMembers    []string `json:"disabled_members,omitempty"`
	AllowSelfResponses bool     `json:"allow_self_responses,omitempty"`
	ActivationStrategy *int     `json:"activation_strategy,omitempty"`
	CreateDate         string   `json:"create_date,omitempty"`
	AvatarURL          string   `json:"avatar_url,omitempty"`
	Fav                bool     `json:"fav,omitempty"`
	AutoModeDelay      int      `json:"auto_mode_delay,omitempty"`
	GenerationMode     int      `json:"generation_mode,omitempty"`
}

func (o *Orchestrator) roomFilePath(id string) (string, string, error) {
	if err := o.ensureReady(); err != nil {
		return "", "", err
	}
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, "/\\") {
		return "", "", fmt.Errorf("invalid room id: %q", id)
	}
	stem := trimmed
	if strings.HasSuffix(strings.ToLower(stem), ".json") {
		stem = stem[:len(stem)-len(".json")]
	}
	clean := compat.SanitizeFilename(stem)
	if clean == "" {
		return "", "", fmt.Errorf("invalid room id: %q", id)
	}
	groupsDir := o.engine.Store.Dirs.Groups
	fullPath := filepath.Join(groupsDir, clean+".json")
	if !compat.IsPathUnderParent(groupsDir, fullPath) || fullPath == groupsDir {
		return "", "", fmt.Errorf("room path escapes groups directory: %q", id)
	}
	return fullPath, clean, nil
}

func (o *Orchestrator) groupChatFilePath(chatID string) (string, string, error) {
	if err := o.ensureReady(); err != nil {
		return "", "", err
	}
	trimmed := strings.TrimSpace(chatID)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, "/\\") {
		return "", "", fmt.Errorf("invalid group chat id: %q", chatID)
	}
	stem := trimmed
	if strings.HasSuffix(strings.ToLower(stem), ".jsonl") {
		stem = stem[:len(stem)-len(".jsonl")]
	}
	clean := compat.SanitizeFilename(stem)
	if clean == "" {
		return "", "", fmt.Errorf("invalid group chat id: %q", chatID)
	}
	chatsDir := o.engine.Store.Dirs.GroupChats
	fullPath := filepath.Join(chatsDir, clean+".jsonl")
	if !compat.IsPathUnderParent(chatsDir, fullPath) || fullPath == chatsDir {
		return "", "", fmt.Errorf("group chat path escapes group chats directory: %q", chatID)
	}
	return fullPath, clean, nil
}

// ListRooms enumerates all rooms in dirs.Groups, gracefully hydrating pre-existing
// SillyTavern group JSON files into VoidWaifu multi-agent rooms automatically.
func (o *Orchestrator) ListRooms() ([]*Room, error) {
	if err := o.ensureReady(); err != nil {
		return nil, err
	}
	groupsDir := o.engine.Store.Dirs.Groups
	entries, err := os.ReadDir(groupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []*Room{}, nil
		}
		return nil, err
	}

	rooms := make([]*Room, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		fullPath := filepath.Join(groupsDir, name)
		if !compat.IsPathUnderParent(groupsDir, fullPath) {
			continue
		}
		stem := name[:len(name)-len(".json")]
		room, _, err := o.readRoomFile(fullPath, stem)
		if err != nil {
			continue
		}
		rooms = append(rooms, room)
	}

	sort.SliceStable(rooms, func(i, j int) bool {
		if rooms[i].UpdatedAt != rooms[j].UpdatedAt {
			return rooms[i].UpdatedAt > rooms[j].UpdatedAt
		}
		ni := strings.ToLower(rooms[i].Name)
		nj := strings.ToLower(rooms[j].Name)
		if ni != nj {
			return ni < nj
		}
		return rooms[i].ID < rooms[j].ID
	})

	return rooms, nil
}

// GetRoom loads a single room by ID from dirs.Groups, hydrating legacy SillyTavern groups if needed.
func (o *Orchestrator) GetRoom(id string) (*Room, error) {
	fullPath, cleanID, err := o.roomFilePath(id)
	if err != nil {
		return nil, err
	}
	room, _, err := o.readRoomFile(fullPath, cleanID)
	if err != nil {
		return nil, err
	}
	return room, nil
}

// SaveRoom validates, normalizes, and atomically persists a Room into dirs.Groups in
// SillyTavern-compatible JSON format. Auto-generates ID, chat_id, and default colors when omitted.
func (o *Orchestrator) SaveRoom(room *Room) (*Room, error) {
	if err := o.ensureReady(); err != nil {
		return nil, err
	}
	if room == nil {
		return nil, errors.New("room is nil")
	}

	copied := cloneRoom(room)
	if strings.TrimSpace(copied.ID) == "" {
		copied.ID = fmt.Sprintf("room_%d_%s", time.Now().UnixMilli(), compat.RandomHex(3))
	}

	fullPath, cleanID, err := o.roomFilePath(copied.ID)
	if err != nil {
		return nil, err
	}
	copied.ID = cleanID

	unlock := o.lockRoom(cleanID)
	defer unlock()

	// Preserve CreatedAt and legacy SillyTavern fields when updating an existing room.
	var existingStored *storedRoomFile
	if _, prev, readErr := o.readRoomFile(fullPath, cleanID); readErr == nil && prev != nil {
		existingStored = prev
	}

	if strings.TrimSpace(copied.Name) == "" {
		copied.Name = "Multi-Agent Room"
	} else {
		copied.Name = strings.TrimSpace(copied.Name)
	}
	copied.Description = strings.TrimSpace(copied.Description)
	copied.Mode = NormalizeMode(copied.Mode)

	if copied.MaxAutoRounds <= 0 {
		copied.MaxAutoRounds = DefaultMaxAutoRounds
	} else if copied.MaxAutoRounds > MaxAllowedRounds {
		copied.MaxAutoRounds = MaxAllowedRounds
	}

	if strings.TrimSpace(copied.ChatID) == "" {
		if existingStored != nil && strings.TrimSpace(existingStored.ChatID) != "" {
			copied.ChatID = existingStored.ChatID
		} else {
			copied.ChatID = cleanID
		}
	}
	if _, cleanChatID, chatErr := o.groupChatFilePath(copied.ChatID); chatErr != nil {
		return nil, chatErr
	} else {
		copied.ChatID = cleanChatID
	}

	// If no voidwaifu_agents were provided, hydrate from SillyTavern members if present.
	if len(copied.Agents) == 0 && len(copied.Members) > 0 {
		copied.Agents = o.hydrateAgentsFromMembers(copied.Members, nil)
	}
	if len(copied.Agents) == 0 {
		return nil, errors.New("room must contain at least one agent")
	}

	seenAgentIDs := make(map[string]struct{}, len(copied.Agents))
	members := make([]string, 0, len(copied.Agents))
	memberSet := make(map[string]struct{})
	disabledMembers := make([]string, 0)

	for i := range copied.Agents {
		a := &copied.Agents[i]
		a.Driver = NormalizeDriver(a.Driver)
		if !IsValidDriver(a.Driver) {
			return nil, fmt.Errorf("agent %d has unsupported driver %q", i, a.Driver)
		}
		if _, err := ValidateDriverBinaryName(a.Driver, a.Binary); err != nil {
			return nil, fmt.Errorf("agent %q: %w", a.Name, err)
		}
		a.Binary = strings.TrimSpace(a.Binary)
		a.Character = strings.TrimSpace(a.Character)
		a.Provider = strings.TrimSpace(a.Provider)
		a.Model = strings.TrimSpace(a.Model)
		a.BaseURL = strings.TrimSpace(a.BaseURL)
		a.Preset = strings.TrimSpace(a.Preset)
		a.SystemPrompt = strings.TrimSpace(a.SystemPrompt)

		if strings.TrimSpace(a.Name) == "" {
			if a.Character != "" {
				a.Name = o.resolveCharacterDisplayName(a.Character)
			} else {
				a.Name = fmt.Sprintf("Agent %d", i+1)
			}
		} else {
			a.Name = strings.TrimSpace(a.Name)
		}

		id := strings.TrimSpace(a.ID)
		if id == "" {
			id = "agent_" + compat.RandomHex(4)
		}
		for {
			if _, dup := seenAgentIDs[id]; !dup {
				break
			}
			id = id + "_" + compat.RandomHex(2)
		}
		a.ID = id
		seenAgentIDs[id] = struct{}{}

		if strings.TrimSpace(a.Color) == "" {
			a.Color = defaultAgentColors[i%len(defaultAgentColors)]
		} else {
			a.Color = strings.TrimSpace(a.Color)
		}

		if a.Talkativeness < 0 {
			a.Talkativeness = 0
		} else if a.Talkativeness > 1 {
			a.Talkativeness = 1
		}

		if a.Character != "" {
			key := strings.ToLower(a.Character)
			if _, exists := memberSet[key]; !exists {
				memberSet[key] = struct{}{}
				members = append(members, a.Character)
			}
			if !a.Enabled {
				disabledMembers = append(disabledMembers, a.Character)
			}
		}
	}

	copied.Members = members
	copied.Worlds = mergeUniqueStrings(copied.Worlds)

	nowISO := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(copied.CreatedAt) == "" {
		if existingStored != nil && strings.TrimSpace(existingStored.CreatedAt) != "" {
			copied.CreatedAt = existingStored.CreatedAt
		} else if existingStored != nil && strings.TrimSpace(existingStored.CreateDate) != "" {
			copied.CreatedAt = existingStored.CreateDate
		} else {
			copied.CreatedAt = nowISO
		}
	}
	copied.UpdatedAt = nowISO

	chats := []string{copied.ChatID}
	if existingStored != nil && len(existingStored.Chats) > 0 {
		chats = mergeUniqueStrings(existingStored.Chats, chats)
	}

	actStrategy := modeToSillyTavernStrategy(copied.Mode)
	stored := storedRoomFile{
		ID:                 copied.ID,
		Name:               copied.Name,
		Description:        copied.Description,
		Mode:               copied.Mode,
		Members:            copied.Members,
		Agents:             copied.Agents,
		Worlds:             copied.Worlds,
		ChatID:             copied.ChatID,
		MaxAutoRounds:      copied.MaxAutoRounds,
		AllowSelfReply:     copied.AllowSelfReply,
		WorkDir:            strings.TrimSpace(copied.WorkDir),
		Sandbox:            strings.TrimSpace(copied.Sandbox),
		CreatedAt:          copied.CreatedAt,
		UpdatedAt:          copied.UpdatedAt,
		Chats:              chats,
		DisabledMembers:    disabledMembers,
		AllowSelfResponses: copied.AllowSelfReply,
		ActivationStrategy: &actStrategy,
		CreateDate:         copied.CreatedAt,
	}
	if existingStored != nil {
		stored.AvatarURL = existingStored.AvatarURL
		stored.Fav = existingStored.Fav
		stored.AutoModeDelay = existingStored.AutoModeDelay
		stored.GenerationMode = existingStored.GenerationMode
	}

	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal room %q: %w", copied.ID, err)
	}
	if err := compat.WriteFileAtomic(fullPath, data, 0o644); err != nil {
		return nil, fmt.Errorf("write room %q: %w", copied.ID, err)
	}

	return cloneRoom(copied), nil
}

// DeleteRoom removes a room JSON definition and optionally deletes its associated group chat JSONL file(s).
func (o *Orchestrator) DeleteRoom(id string, deleteChat bool) error {
	fullPath, cleanID, err := o.roomFilePath(id)
	if err != nil {
		return err
	}

	unlock := o.lockRoom(cleanID)
	defer unlock()

	if deleteChat {
		if room, stored, readErr := o.readRoomFile(fullPath, cleanID); readErr == nil && room != nil {
			chatIDs := []string{room.ChatID}
			if stored != nil && len(stored.Chats) > 0 {
				chatIDs = mergeUniqueStrings(chatIDs, stored.Chats)
			}
			for _, cid := range chatIDs {
				if chatPath, _, pathErr := o.groupChatFilePath(cid); pathErr == nil {
					if rmErr := os.Remove(chatPath); rmErr != nil && !os.IsNotExist(rmErr) {
						return fmt.Errorf("delete group chat %q: %w", cid, rmErr)
					}
				}
			}
		}
	}

	if err := os.Remove(fullPath); err != nil {
		return err
	}
	return nil
}

// GetRoomMessages reads the room's SillyTavern-compatible JSONL transcript from dirs.GroupChats.
func (o *Orchestrator) GetRoomMessages(roomID string) (*compat.ChatHeader, []compat.ChatMessage, error) {
	room, err := o.GetRoom(roomID)
	if err != nil {
		return nil, nil, err
	}
	return o.readRoomMessages(room)
}

// ClearRoomMessages resets a room's group chat JSONL file to an empty conversation header.
func (o *Orchestrator) ClearRoomMessages(roomID string) error {
	room, err := o.GetRoom(roomID)
	if err != nil {
		return err
	}
	unlock := o.lockRoom(room.ID)
	defer unlock()

	header := defaultRoomChatHeader(room)
	return o.writeRoomMessagesLocked(room, header, []compat.ChatMessage{})
}

// AppendRoomMessage atomically appends a single message to a room's group chat JSONL file.
func (o *Orchestrator) AppendRoomMessage(roomID string, msg compat.ChatMessage) error {
	room, err := o.GetRoom(roomID)
	if err != nil {
		return err
	}
	unlock := o.lockRoom(room.ID)
	defer unlock()

	header, messages, err := o.readRoomMessages(room)
	if err != nil {
		return err
	}
	if strings.TrimSpace(msg.SendDate) == "" {
		msg.SendDate = time.Now().UTC().Format(time.RFC3339)
	}
	messages = append(messages, msg)
	return o.writeRoomMessagesLocked(room, header, messages)
}

// SelectNextAgent delegates to the package-level SelectNextAgent speaker selection algorithm.
func (o *Orchestrator) SelectNextAgent(
	room *Room,
	history []compat.ChatMessage,
	mode OrchestrationMode,
	targetAgentID string,
) (*AgentParticipant, error) {
	return SelectNextAgent(room, history, mode, targetAgentID)
}

// SelectNextAgent chooses which enabled agent speaks next based on explicit target override,
// @AgentName mentions in the latest message, and the active orchestration mode.
func SelectNextAgent(
	room *Room,
	history []compat.ChatMessage,
	mode OrchestrationMode,
	targetAgentID string,
) (*AgentParticipant, error) {
	if room == nil {
		return nil, errors.New("room is nil")
	}

	enabled := enabledAgents(room)
	if len(enabled) == 0 {
		return nil, errors.New("no enabled agents in room")
	}

	// 1. Explicit target override always wins.
	if target := strings.TrimSpace(targetAgentID); target != "" {
		for _, a := range room.Agents {
			if a.ID == target || strings.EqualFold(strings.TrimSpace(a.Name), target) {
				if !a.Enabled {
					return nil, fmt.Errorf("target agent %q is disabled", a.Name)
				}
				chosen := a
				return &chosen, nil
			}
		}
		return nil, fmt.Errorf("target agent %q not found in room", target)
	}

	effectiveMode := NormalizeMode(mode)
	lastMsg, hasLast := latestNonSystemMessage(history)
	lastSpeakerID := ""
	if hasLast && !lastMsg.IsUser {
		lastSpeakerID = extractSpeakerAgentID(lastMsg, room)
	}

	// 2. Check for explicit @AgentName mentions in the latest message (case-insensitive).
	if hasLast && strings.TrimSpace(lastMsg.Mes) != "" {
		if mentioned := findMentionedAgent(enabled, lastMsg.Mes, lastSpeakerID, room.AllowSelfReply); mentioned != nil {
			chosen := *mentioned
			return &chosen, nil
		}
	}

	// 3. Mode-specific speaker selection.
	switch effectiveMode {
	case ModeManual:
		return nil, errors.New("manual mode requires target_agent_id or an @AgentName mention")

	case ModeRoundRobin, ModeAutonomous:
		if len(enabled) == 1 {
			chosen := enabled[0]
			return &chosen, nil
		}
		if lastSpeakerID == "" {
			chosen := enabled[0]
			return &chosen, nil
		}
		lastIdx := -1
		for idx, a := range enabled {
			if a.ID == lastSpeakerID {
				lastIdx = idx
				break
			}
		}
		if lastIdx < 0 {
			chosen := enabled[0]
			return &chosen, nil
		}
		chosen := enabled[(lastIdx+1)%len(enabled)]
		return &chosen, nil

	case ModeNatural:
		candidates := make([]AgentParticipant, 0, len(enabled))
		for _, a := range enabled {
			if a.ID == lastSpeakerID && !room.AllowSelfReply && len(enabled) > 1 {
				continue
			}
			candidates = append(candidates, a)
		}
		if len(candidates) == 0 {
			candidates = enabled
		}

		latestLower := ""
		if hasLast {
			latestLower = strings.ToLower(lastMsg.Mes)
		}
		recentSpeakers := recentSpeakerDepths(history, room, 4)

		bestIdx := 0
		bestScore := -1e9
		for i, cand := range candidates {
			score := scoreNaturalCandidate(cand, latestLower, recentSpeakers)
			if score > bestScore {
				bestScore = score
				bestIdx = i
			}
		}
		chosen := candidates[bestIdx]
		return &chosen, nil

	default:
		chosen := enabled[0]
		return &chosen, nil
	}
}

// Run executes a multi-agent conversation run inside a room, coordinating speaker turns,
// live streaming deltas across native LLM and external CLI drivers, and atomic group JSONL persistence.
func (o *Orchestrator) Run(ctx context.Context, opts RunOptions, onEvent func(RoomEvent)) (*RunResult, error) {
	if err := o.ensureReady(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roomID := strings.TrimSpace(opts.RoomID)
	if roomID == "" {
		return nil, errors.New("room_id is required")
	}

	runStart := time.Now()
	emit := func(ev RoomEvent) {
		if onEvent == nil {
			return
		}
		if ev.Timestamp == "" {
			ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if ev.RoomID == "" {
			ev.RoomID = roomID
		}
		onEvent(ev)
	}
	emitErr := func(round int, speaker *AgentParticipant, err error) {
		ev := RoomEvent{
			Type:      EventError,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			RoomID:    roomID,
			Round:     round,
			Data: map[string]any{
				"error": err.Error(),
			},
		}
		if speaker != nil {
			ev.AgentID = speaker.ID
			ev.AgentName = speaker.Name
			ev.Driver = string(NormalizeDriver(speaker.Driver))
		}
		emit(ev)
	}

	unlock := o.lockRoom(roomID)
	defer unlock()

	room, err := o.GetRoom(roomID)
	if err != nil {
		emitErr(0, nil, err)
		return nil, err
	}
	roomID = room.ID

	enabled := enabledAgents(room)
	if len(enabled) == 0 {
		err := errors.New("no enabled agents in room")
		emitErr(0, nil, err)
		return nil, err
	}

	mode := room.Mode
	if strings.TrimSpace(string(opts.Mode)) != "" {
		mode = NormalizeMode(opts.Mode)
	}

	userName := strings.TrimSpace(opts.UserName)
	if userName == "" {
		userName = o.resolveDefaultUserName()
	}

	header, history, err := o.readRoomMessages(room)
	if err != nil {
		emitErr(0, nil, err)
		return nil, err
	}

	saved := false
	if strings.TrimSpace(opts.Prompt) != "" {
		userMsg := compat.ChatMessage{
			Name:     userName,
			IsUser:   true,
			IsSystem: false,
			SendDate: time.Now().UTC().Format(time.RFC3339),
			Mes:      opts.Prompt,
			Extra: map[string]any{
				"room_id": room.ID,
			},
		}
		history = append(history, userMsg)
		if !opts.Ephemeral && !opts.DryRun {
			if err := o.writeRoomMessagesLocked(room, header, history); err != nil {
				emitErr(0, nil, err)
				return nil, err
			}
			saved = true
		}
	}

	rounds := resolveRunRounds(room, enabled, history, mode, opts)

	emit(RoomEvent{
		Type:   EventRoomStarted,
		RoomID: room.ID,
		Data: map[string]any{
			"room_name":     room.Name,
			"chat_id":       room.ChatID,
			"mode":          string(mode),
			"rounds":        rounds,
			"dry_run":       opts.DryRun,
			"ephemeral":     opts.Ephemeral,
			"agent_count":   len(enabled),
			"history_count": len(history),
		},
	})

	turns := make([]AgentTurnSummary, 0, rounds)

	for round := 1; round <= rounds; round++ {
		if err := ctx.Err(); err != nil {
			emitErr(round, nil, err)
			return nil, err
		}

		roundTarget := ""
		if round == 1 {
			roundTarget = opts.TargetAgentID
		}

		speaker, err := SelectNextAgent(room, history, mode, roundTarget)
		if err != nil {
			emitErr(round, nil, err)
			return nil, err
		}

		driver := NormalizeDriver(speaker.Driver)
		emit(RoomEvent{
			Type:      EventAgentTurnStarted,
			RoomID:    room.ID,
			Round:     round,
			AgentID:   speaker.ID,
			AgentName: speaker.Name,
			Driver:    string(driver),
			Data: map[string]any{
				"color":     speaker.Color,
				"character": speaker.Character,
				"model":     firstNonEmpty(opts.ModelOverride, speaker.Model),
			},
		})

		prepared := compileAgentTurnPrompt(o.engine, room, *speaker, history, userName, mode)

		// Resolve effective sandbox (default "danger-full-access") and working directory.
		effectiveSandbox := firstNonEmpty(opts.Sandbox, room.Sandbox)
		effectiveWorkDir := firstNonEmpty(opts.WorkDir, room.WorkDir)
		if o.engine != nil && o.engine.Store != nil && o.engine.Store.Presets != nil {
			if settings, sErr := o.engine.Store.Presets.GetSettings(); sErr == nil && settings != nil {
				if effectiveSandbox == "" {
					if v, ok := settings["sandbox"].(string); ok {
						effectiveSandbox = strings.TrimSpace(v)
					}
				}
				if effectiveSandbox == "" {
					if oai, ok := settings["oai_settings"].(map[string]any); ok {
						if v, ok := oai["codex_sandbox"].(string); ok {
							effectiveSandbox = strings.TrimSpace(v)
						}
					}
				}
				if effectiveWorkDir == "" {
					if v, ok := settings["work_dir"].(string); ok {
						effectiveWorkDir = strings.TrimSpace(v)
					}
				}
				if effectiveWorkDir == "" {
					if oai, ok := settings["oai_settings"].(map[string]any); ok {
						if v, ok := oai["work_dir"].(string); ok {
							effectiveWorkDir = strings.TrimSpace(v)
						}
					}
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

		if opts.DryRun {
			drySummary := AgentTurnSummary{
				Round:      round,
				AgentID:    speaker.ID,
				AgentName:  speaker.Name,
				Driver:     driver,
				Model:      firstNonEmpty(opts.ModelOverride, speaker.Model),
				DurationMs: 0,
			}
			turns = append(turns, drySummary)

			emit(RoomEvent{
				Type:      EventAgentTurnCompleted,
				RoomID:    room.ID,
				Round:     round,
				AgentID:   speaker.ID,
				AgentName: speaker.Name,
				Driver:    string(driver),
				Data: map[string]any{
					"dry_run":          true,
					"messages":         prepared.Built.Messages,
					"matched_worlds":   prepared.Built.MatchedWorlds,
					"estimated_tokens": prepared.Built.EstimatedTokens,
				},
			})
			break
		}

		enableAPIControl := !strings.EqualFold(effectiveSandbox, "read-only") && o.engine != nil && o.engine.APIHandler != nil
		turnPrepared := *prepared
		turnBuilt := *prepared.Built
		turnBuilt.Messages = append([]llm.Message(nil), prepared.Built.Messages...)
		if enableAPIControl {
			var uiCtx agent.UIContext
			if opts.UIContext != nil {
				uiCtx = *opts.UIContext
			}
			if capPrompt := agent.BuildCharacterCapabilityPrompt(effectiveWorkDir, effectiveSandbox, uiCtx); capPrompt != "" {
				turnBuilt.Messages = append([]llm.Message{{Role: "system", Content: capPrompt}}, turnBuilt.Messages...)
			}
		}
		turnPrepared.Built = &turnBuilt

		turnOpts := opts
		turnOpts.Sandbox = effectiveSandbox
		turnOpts.WorkDir = effectiveWorkDir

		maxSteps := opts.MaxActionSteps // <= 0 means unlimited
		turnStart := time.Now()
		var (
			finalContent   string
			reasoningParts []string
			toolEvents     []string
			executedActs   []agent.ActionRecord
			totalUsage     llm.Usage
			resolvedModel  = firstNonEmpty(opts.ModelOverride, speaker.Model)
			routedVia      = string(driver)
		)

		for step := 1; maxSteps <= 0 || step <= maxSteps; step++ {
			if err := ctx.Err(); err != nil {
				emitErr(round, speaker, err)
				return nil, err
			}

			var tagFilter agent.ActionTagFilter
			stepRes, err := executeAgentTurn(ctx, o.engine, *speaker, &turnPrepared, turnOpts, func(delta llm.StreamDelta) {
				if delta.ToolEvent != "" {
					toolEvents = append(toolEvents, delta.ToolEvent)
				}
				visible := delta.Content
				if enableAPIControl && visible != "" {
					visible = tagFilter.Feed(visible)
				}
				if visible == "" && delta.Reasoning == "" && delta.ToolEvent == "" && delta.FinishReason == "" && delta.Usage == nil {
					return
				}
				payload := map[string]any{
					"content":       visible,
					"reasoning":     delta.Reasoning,
					"finish_reason": delta.FinishReason,
				}
				if delta.ToolEvent != "" {
					payload["tool_event"] = delta.ToolEvent
				}
				if delta.Usage != nil {
					payload["usage"] = *delta.Usage
				}
				emit(RoomEvent{
					Type:      EventAgentDelta,
					RoomID:    room.ID,
					Round:     round,
					AgentID:   speaker.ID,
					AgentName: speaker.Name,
					Driver:    string(driver),
					Data:      payload,
				})
			})
			if enableAPIControl {
				if rem := tagFilter.Flush(); rem != "" {
					emit(RoomEvent{
						Type:      EventAgentDelta,
						RoomID:    room.ID,
						Round:     round,
						AgentID:   speaker.ID,
						AgentName: speaker.Name,
						Driver:    string(driver),
						Data: map[string]any{
							"content":   rem,
							"reasoning": "",
						},
					})
				}
			}
			if err != nil {
				emitErr(round, speaker, err)
				return nil, err
			}

			if stepRes.Model != "" {
				resolvedModel = stepRes.Model
			}
			if stepRes.RoutedVia != "" {
				routedVia = stepRes.RoutedVia
			}
			totalUsage.PromptTokens += stepRes.Usage.PromptTokens
			totalUsage.CompletionTokens += stepRes.Usage.CompletionTokens
			totalUsage.TotalTokens += stepRes.Usage.TotalTokens
			if rText := strings.TrimSpace(stepRes.Reasoning); rText != "" {
				reasoningParts = append(reasoningParts, rText)
			}

			if !enableAPIControl {
				finalContent = stepRes.Content
				break
			}

			planned, cleanedReply, parseErr := agent.ParseActions(stepRes.Content)
			turnBuilt.Messages = append(turnBuilt.Messages, llm.Message{
				Role:    "assistant",
				Content: stepRes.Content,
			})

			if parseErr != nil {
				if maxSteps <= 0 || step < maxSteps {
					turnBuilt.Messages = append(turnBuilt.Messages, llm.Message{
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
				rec, obs := agent.ExecuteAction(ctx, o.engine.APIHandler, o.engine.EventBus, step, act, func(evType string, st int, data any) {
					mapped := ""
					switch evType {
					case "agent.action.started":
						mapped = EventAgentActionStarted
					case "agent.action.completed":
						mapped = EventAgentActionCompleted
					case "agent.ui_refresh":
						mapped = EventAgentUIRefresh
					}
					if mapped == "" {
						return
					}
					emit(RoomEvent{
						Type:      mapped,
						RoomID:    room.ID,
						Round:     round,
						AgentID:   speaker.ID,
						AgentName: speaker.Name,
						Driver:    string(driver),
						Data:      data,
					})
				})
				executedActs = append(executedActs, rec)
				stepObs = append(stepObs, obs)
			}

			if maxSteps <= 0 || step < maxSteps {
				obsJSON, _ := json.Marshal(stepObs)
				turnBuilt.Messages = append(turnBuilt.Messages, llm.Message{
					Role: "user",
					Content: fmt.Sprintf(
						"[VoidWaifu Action Execution Results - Step %d]\n%s\n\nInspect the results above. If additional VoidWaifu API calls or UI actions are needed, emit another <vw_actions> block. Otherwise, reply naturally in the room WITHOUT a <vw_actions> block.",
						step, string(obsJSON),
					),
				})
			}
		}

		if strings.TrimSpace(finalContent) == "" && len(executedActs) > 0 {
			finalContent = agent.SynthesizeFallbackReply(executedActs)
		}
		combinedReasoning := strings.Join(reasoningParts, "\n\n")
		turnDurMs := time.Since(turnStart).Milliseconds()

		summary := AgentTurnSummary{
			Round:      round,
			AgentID:    speaker.ID,
			AgentName:  speaker.Name,
			Driver:     driver,
			Model:      resolvedModel,
			Content:    finalContent,
			Reasoning:  combinedReasoning,
			ToolEvents: toolEvents,
			Actions:    executedActs,
			DurationMs: turnDurMs,
			Usage:      totalUsage,
		}
		turns = append(turns, summary)

		emit(RoomEvent{
			Type:      EventAgentTurnCompleted,
			RoomID:    room.ID,
			Round:     round,
			AgentID:   speaker.ID,
			AgentName: speaker.Name,
			Driver:    string(driver),
			Data:      summary,
		})

		extra := map[string]any{
			"agent_id":  speaker.ID,
			"driver":    string(driver),
			"model":     resolvedModel,
			"reasoning": combinedReasoning,
			"room_id":   room.ID,
			"round":     round,
			"sandbox":   effectiveSandbox,
		}
		if effectiveWorkDir != "" {
			extra["work_dir"] = effectiveWorkDir
		}
		if routedVia != "" {
			extra["routed_via"] = routedVia
		}
		if len(toolEvents) > 0 {
			extra["tool_events"] = toolEvents
		}
		if len(executedActs) > 0 {
			extra["actions"] = executedActs
		}
		if speaker.Character != "" {
			extra["character_avatar"] = speaker.Character
		}

		agentMsg := compat.ChatMessage{
			Name:     speaker.Name,
			IsUser:   false,
			IsSystem: false,
			SendDate: time.Now().UTC().Format(time.RFC3339),
			Mes:      finalContent,
			Extra:    extra,
		}
		history = append(history, agentMsg)

		if !opts.Ephemeral {
			if err := o.writeRoomMessagesLocked(room, header, history); err != nil {
				emitErr(round, speaker, err)
				return nil, err
			}
			saved = true
			emit(RoomEvent{
				Type:      EventRoomSaved,
				RoomID:    room.ID,
				Round:     round,
				AgentID:   speaker.ID,
				AgentName: speaker.Name,
				Driver:    string(driver),
				Data: map[string]any{
					"chat_id":       room.ChatID,
					"message_count": len(history),
				},
			})
		}
	}

	result := &RunResult{
		RoomID:     room.ID,
		ChatID:     room.ChatID,
		Turns:      turns,
		Saved:      saved,
		DurationMs: time.Since(runStart).Milliseconds(),
	}

	emit(RoomEvent{
		Type:   EventRoomCompleted,
		RoomID: room.ID,
		Data:   result,
	})

	return result, nil
}

// ---------------------------------------------------------------------------
// Internal helpers: room storage, JSONL persistence, and speaker selection
// ---------------------------------------------------------------------------

func (o *Orchestrator) readRoomFile(fullPath, fallbackID string) (*Room, *storedRoomFile, error) {
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, nil, err
	}
	var stored storedRoomFile
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, nil, fmt.Errorf("parse room JSON %q: %w", fallbackID, err)
	}

	id := strings.TrimSpace(stored.ID)
	if id == "" {
		id = fallbackID
	}
	name := strings.TrimSpace(stored.Name)
	if name == "" {
		name = "Room " + id
	}
	chatID := strings.TrimSpace(stored.ChatID)
	if chatID == "" && len(stored.Chats) > 0 {
		chatID = strings.TrimSpace(stored.Chats[0])
	}
	if chatID == "" {
		chatID = id
	}

	mode := stored.Mode
	if strings.TrimSpace(string(mode)) == "" {
		if stored.ActivationStrategy != nil {
			mode = sillyTavernStrategyToMode(*stored.ActivationStrategy)
		} else {
			mode = ModeRoundRobin
		}
	} else {
		mode = NormalizeMode(mode)
	}

	allowSelf := stored.AllowSelfReply || stored.AllowSelfResponses
	maxAuto := stored.MaxAutoRounds
	if maxAuto <= 0 {
		maxAuto = DefaultMaxAutoRounds
	} else if maxAuto > MaxAllowedRounds {
		maxAuto = MaxAllowedRounds
	}

	createdAt := firstNonEmpty(stored.CreatedAt, stored.CreateDate)
	updatedAt := firstNonEmpty(stored.UpdatedAt, createdAt)
	if createdAt == "" {
		if info, statErr := os.Stat(fullPath); statErr == nil {
			ts := info.ModTime().UTC().Format(time.RFC3339)
			createdAt = ts
			if updatedAt == "" {
				updatedAt = ts
			}
		}
	}

	agents := stored.Agents
	if len(agents) == 0 && len(stored.Members) > 0 {
		agents = o.hydrateAgentsFromMembers(stored.Members, stored.DisabledMembers)
	} else {
		agents = normalizeLoadedAgents(agents)
	}

	members := stored.Members
	if members == nil {
		members = []string{}
	}

	room := &Room{
		ID:             id,
		Name:           name,
		Description:    stored.Description,
		Mode:           mode,
		Members:        members,
		Agents:         agents,
		Worlds:         stored.Worlds,
		ChatID:         chatID,
		MaxAutoRounds:  maxAuto,
		AllowSelfReply: allowSelf,
		WorkDir:        strings.TrimSpace(stored.WorkDir),
		Sandbox:        strings.TrimSpace(stored.Sandbox),
		CreatedAt:      createdAt,
		UpdatedAt:      updatedAt,
	}
	return room, &stored, nil
}

func (o *Orchestrator) hydrateAgentsFromMembers(members, disabledMembers []string) []AgentParticipant {
	disabledSet := make(map[string]struct{}, len(disabledMembers))
	for _, d := range disabledMembers {
		disabledSet[strings.ToLower(strings.TrimSpace(d))] = struct{}{}
	}

	usedIDs := make(map[string]struct{}, len(members))
	agents := make([]AgentParticipant, 0, len(members))
	for idx, rawAvatar := range members {
		avatar := strings.TrimSpace(rawAvatar)
		if avatar == "" {
			continue
		}
		displayName := o.resolveCharacterDisplayName(avatar)
		stem := strings.TrimSuffix(avatar, filepath.Ext(avatar))
		baseID := "agent_" + strings.ToLower(compat.SanitizeFilename(stem))
		id := baseID
		suffix := 2
		for {
			if _, exists := usedIDs[id]; !exists {
				break
			}
			id = fmt.Sprintf("%s_%d", baseID, suffix)
			suffix++
		}
		usedIDs[id] = struct{}{}

		_, isDisabled := disabledSet[strings.ToLower(avatar)]
		agents = append(agents, AgentParticipant{
			ID:            id,
			Name:          displayName,
			Driver:        DriverLLM,
			Character:     avatar,
			Color:         defaultAgentColors[idx%len(defaultAgentColors)],
			Talkativeness: DefaultTalkativeness,
			Enabled:       !isDisabled,
		})
	}
	return agents
}

func normalizeLoadedAgents(agents []AgentParticipant) []AgentParticipant {
	if len(agents) == 0 {
		return []AgentParticipant{}
	}
	out := make([]AgentParticipant, len(agents))
	for i, a := range agents {
		a.Driver = NormalizeDriver(a.Driver)
		if strings.TrimSpace(a.ID) == "" {
			a.ID = fmt.Sprintf("agent_%d", i+1)
		}
		if strings.TrimSpace(a.Name) == "" {
			a.Name = fmt.Sprintf("Agent %d", i+1)
		}
		if strings.TrimSpace(a.Color) == "" {
			a.Color = defaultAgentColors[i%len(defaultAgentColors)]
		}
		if a.Talkativeness < 0 {
			a.Talkativeness = 0
		} else if a.Talkativeness > 1 {
			a.Talkativeness = 1
		}
		out[i] = a
	}
	return out
}

func (o *Orchestrator) resolveCharacterDisplayName(avatar string) string {
	if o != nil && o.engine != nil && o.engine.Store != nil && o.engine.Store.Characters != nil {
		if card, err := o.engine.Store.Characters.Get(avatar); err == nil && card != nil && strings.TrimSpace(card.Name) != "" {
			return strings.TrimSpace(card.Name)
		}
	}
	stem := strings.TrimSuffix(strings.TrimSpace(avatar), filepath.Ext(avatar))
	if stem != "" {
		return stem
	}
	return "Agent"
}

func (o *Orchestrator) resolveDefaultUserName() string {
	if o != nil && o.engine != nil && o.engine.Store != nil && o.engine.Store.Presets != nil {
		if settings, err := o.engine.Store.Presets.GetSettings(); err == nil && settings != nil {
			if name, ok := settings["name1"].(string); ok && strings.TrimSpace(name) != "" {
				return strings.TrimSpace(name)
			}
			if name, ok := settings["username"].(string); ok && strings.TrimSpace(name) != "" {
				return strings.TrimSpace(name)
			}
		}
	}
	return "User"
}

func defaultRoomChatHeader(room *Room) *compat.ChatHeader {
	createDate := room.CreatedAt
	if strings.TrimSpace(createDate) == "" {
		createDate = time.Now().UTC().Format(time.RFC3339)
	}
	return &compat.ChatHeader{
		UserName:      "User",
		CharacterName: room.Name,
		CreateDate:    createDate,
		ChatMetadata: map[string]any{
			"room_id": room.ID,
		},
	}
}

func (o *Orchestrator) readRoomMessages(room *Room) (*compat.ChatHeader, []compat.ChatMessage, error) {
	chatPath, _, err := o.groupChatFilePath(room.ChatID)
	if err != nil {
		return nil, nil, err
	}

	raw, err := os.ReadFile(chatPath)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultRoomChatHeader(room), []compat.ChatMessage{}, nil
		}
		return nil, nil, fmt.Errorf("read group chat %q: %w", room.ChatID, err)
	}

	header := defaultRoomChatHeader(room)
	messages := make([]compat.ChatMessage, 0)

	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), groupChatMaxLineBytes)

	firstLine := true
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if firstLine {
			firstLine = false
			if isJSONLHeaderLine(line) {
				var parsedHeader compat.ChatHeader
				if err := json.Unmarshal(line, &parsedHeader); err == nil {
					if parsedHeader.ChatMetadata == nil {
						parsedHeader.ChatMetadata = map[string]any{"room_id": room.ID}
					}
					header = &parsedHeader
					continue
				}
			}
		}

		var msg compat.ChatMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		messages = append(messages, msg)
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("scan group chat %q: %w", room.ChatID, err)
	}

	return header, messages, nil
}

func (o *Orchestrator) writeRoomMessagesLocked(room *Room, header *compat.ChatHeader, messages []compat.ChatMessage) error {
	chatPath, _, err := o.groupChatFilePath(room.ChatID)
	if err != nil {
		return err
	}
	if header == nil {
		header = defaultRoomChatHeader(room)
	}
	if header.ChatMetadata == nil {
		header.ChatMetadata = map[string]any{"room_id": room.ID}
	}

	var buf bytes.Buffer
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return fmt.Errorf("marshal group chat header: %w", err)
	}
	buf.Write(headerBytes)
	buf.WriteByte('\n')

	for _, msg := range messages {
		lineBytes, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("marshal group chat message: %w", err)
		}
		buf.Write(lineBytes)
		buf.WriteByte('\n')
	}

	return compat.WriteFileAtomic(chatPath, buf.Bytes(), 0o644)
}

func isJSONLHeaderLine(line []byte) bool {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(line, &probe); err != nil || probe == nil {
		return false
	}
	if _, hasMes := probe["mes"]; hasMes {
		return false
	}
	if _, hasMeta := probe["chat_metadata"]; hasMeta {
		return true
	}
	_, hasUser := probe["user_name"]
	_, hasChar := probe["character_name"]
	return hasUser || hasChar
}

func resolveRunRounds(room *Room, enabled []AgentParticipant, history []compat.ChatMessage, mode OrchestrationMode, opts RunOptions) int {
	if opts.DryRun {
		return 1
	}
	rounds := opts.Rounds
	if rounds <= 0 {
		switch {
		case strings.TrimSpace(opts.TargetAgentID) != "" || mode == ModeManual:
			rounds = 1
		case mode == ModeNatural:
			rounds = 1
		case mode == ModeRoundRobin:
			if lastMsg, ok := latestNonSystemMessage(history); ok && hasMentionInText(enabled, lastMsg.Mes) {
				rounds = 1
			} else {
				rounds = len(enabled)
			}
		case mode == ModeAutonomous:
			if room.MaxAutoRounds > 0 {
				rounds = room.MaxAutoRounds
			} else {
				rounds = DefaultMaxAutoRounds
			}
		default:
			rounds = 1
		}
	}
	if rounds < 1 {
		rounds = 1
	}
	if rounds > MaxAllowedRounds {
		rounds = MaxAllowedRounds
	}
	return rounds
}

func enabledAgents(room *Room) []AgentParticipant {
	if room == nil {
		return nil
	}
	out := make([]AgentParticipant, 0, len(room.Agents))
	for _, a := range room.Agents {
		if a.Enabled {
			out = append(out, a)
		}
	}
	return out
}

func latestNonSystemMessage(history []compat.ChatMessage) (compat.ChatMessage, bool) {
	for i := len(history) - 1; i >= 0; i-- {
		if !history[i].IsSystem && strings.TrimSpace(history[i].Mes) != "" {
			return history[i], true
		}
	}
	return compat.ChatMessage{}, false
}

func extractSpeakerAgentID(msg compat.ChatMessage, room *Room) string {
	if msg.IsUser || msg.IsSystem || room == nil {
		return ""
	}
	if msg.Extra != nil {
		if rawID, ok := msg.Extra["agent_id"].(string); ok && strings.TrimSpace(rawID) != "" {
			return strings.TrimSpace(rawID)
		}
	}
	for _, a := range room.Agents {
		if isMessageFromAgent(msg, a) {
			return a.ID
		}
	}
	return ""
}

func hasMentionInText(agents []AgentParticipant, text string) bool {
	return findMentionedAgent(agents, text, "", true) != nil
}

// findMentionedAgent locates the earliest case-insensitive @AgentName or @AgentID mention in text,
// avoiding email addresses and partial-prefix collisions, while respecting AllowSelfReply.
func findMentionedAgent(agents []AgentParticipant, text string, lastSpeakerID string, allowSelf bool) *AgentParticipant {
	if len(agents) == 0 || !strings.Contains(text, "@") {
		return nil
	}
	lowerText := strings.ToLower(text)

	type candidateMatch struct {
		pos   int
		len   int
		agent *AgentParticipant
	}

	var bestNonSelf *candidateMatch
	var bestSelf *candidateMatch

	for idx := range agents {
		a := &agents[idx]
		targets := []string{strings.TrimSpace(a.Name), strings.TrimSpace(a.ID)}
		for _, rawTarget := range targets {
			if rawTarget == "" {
				continue
			}
			needle := "@" + strings.ToLower(rawTarget)
			searchFrom := 0
			for searchFrom < len(lowerText) {
				rel := strings.Index(lowerText[searchFrom:], needle)
				if rel < 0 {
					break
				}
				pos := searchFrom + rel
				end := pos + len(needle)
				searchFrom = pos + 1

				if !isMentionBoundaryBefore(lowerText, pos) || !isMentionBoundaryAfter(lowerText, end) {
					continue
				}

				cand := &candidateMatch{pos: pos, len: len(needle), agent: a}
				if a.ID == lastSpeakerID {
					if bestSelf == nil || cand.pos < bestSelf.pos || (cand.pos == bestSelf.pos && cand.len > bestSelf.len) {
						bestSelf = cand
					}
				} else {
					if bestNonSelf == nil || cand.pos < bestNonSelf.pos || (cand.pos == bestNonSelf.pos && cand.len > bestNonSelf.len) {
						bestNonSelf = cand
					}
				}
				break
			}
		}
	}

	if bestNonSelf != nil {
		return bestNonSelf.agent
	}
	if bestSelf != nil && (allowSelf || len(agents) == 1) {
		return bestSelf.agent
	}
	return nil
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isMentionBoundaryBefore(s string, pos int) bool {
	if pos <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:pos])
	if r < utf8.RuneSelf {
		return !isASCIIWordByte(byte(r))
	}
	// Non-ASCII characters (e.g. CJK prose without spaces before @Name) are valid mention boundaries.
	return true
}

func isMentionBoundaryAfter(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[end:])
	if r < utf8.RuneSelf {
		return !isASCIIWordByte(byte(r))
	}
	return true
}

func scoreNaturalCandidate(cand AgentParticipant, latestLower string, recentDepth map[string]int) float64 {
	talk := cand.Talkativeness
	if talk <= 0 {
		talk = 0.25
	}
	if talk > 1.0 {
		talk = 1.0
	}

	score := talk

	if latestLower != "" {
		nameLower := strings.ToLower(strings.TrimSpace(cand.Name))
		if nameLower != "" && containsWholePhrase(latestLower, nameLower) {
			score += 3.0
		}

		// Score distinctive keywords drawn from agent name, character stem, and system prompt.
		kwHits := 0
		for _, kw := range extractAgentKeywords(cand) {
			if containsWholePhrase(latestLower, kw) {
				kwHits++
				if kwHits >= 3 {
					break
				}
			}
		}
		score += float64(kwHits) * 0.55
	}

	// Gently encourage balanced participation across recent turns.
	if depth, ok := recentDepth[cand.ID]; ok {
		if depth <= 2 {
			score -= 0.25
		}
	} else {
		score += 0.15
	}

	// Small bounded tie-breaking jitter so equal-score agents alternate organically.
	score += rand.Float64() * 0.12
	return score
}

func extractAgentKeywords(a AgentParticipant) []string {
	seen := make(map[string]struct{})
	var keywords []string
	addToken := func(tok string) {
		t := strings.ToLower(strings.TrimSpace(tok))
		if len([]rune(t)) < 3 {
			return
		}
		if _, stop := naturalStopWords[t]; stop {
			return
		}
		if _, exists := seen[t]; exists {
			return
		}
		seen[t] = struct{}{}
		keywords = append(keywords, t)
	}

	for _, tok := range splitWords(a.Name) {
		addToken(tok)
	}
	if a.Character != "" {
		stem := strings.TrimSuffix(a.Character, filepath.Ext(a.Character))
		for _, tok := range splitWords(stem) {
			addToken(tok)
		}
	}
	promptTokens := splitWords(a.SystemPrompt)
	for i := 0; i < len(promptTokens) && len(keywords) < 12; i++ {
		addToken(promptTokens[i])
	}
	return keywords
}

var naturalStopWords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "that": {}, "with": {}, "you": {}, "are": {}, "this": {},
	"from": {}, "your": {}, "have": {}, "will": {}, "not": {}, "but": {}, "all": {}, "can": {},
	"about": {}, "into": {}, "only": {}, "they": {}, "their": {}, "who": {}, "what": {}, "when": {},
	"agent": {}, "assistant": {}, "role": {}, "system": {}, "prompt": {}, "room": {},
}

func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func containsWholePhrase(haystack, phrase string) bool {
	if haystack == "" || phrase == "" {
		return false
	}
	searchFrom := 0
	for searchFrom < len(haystack) {
		rel := strings.Index(haystack[searchFrom:], phrase)
		if rel < 0 {
			return false
		}
		pos := searchFrom + rel
		end := pos + len(phrase)
		searchFrom = pos + 1
		if isMentionBoundaryBefore(haystack, pos) && isMentionBoundaryAfter(haystack, end) {
			return true
		}
	}
	return false
}

func recentSpeakerDepths(history []compat.ChatMessage, room *Room, window int) map[string]int {
	depths := make(map[string]int)
	seen := 0
	for i := len(history) - 1; i >= 0 && seen < window; i-- {
		msg := history[i]
		if msg.IsSystem || strings.TrimSpace(msg.Mes) == "" {
			continue
		}
		seen++
		if !msg.IsUser {
			if id := extractSpeakerAgentID(msg, room); id != "" {
				if _, exists := depths[id]; !exists {
					depths[id] = seen
				}
			}
		}
	}
	return depths
}

func modeToSillyTavernStrategy(mode OrchestrationMode) int {
	switch NormalizeMode(mode) {
	case ModeNatural:
		return 0
	case ModeManual:
		return 2
	default:
		return 1
	}
}

func sillyTavernStrategyToMode(strategy int) OrchestrationMode {
	switch strategy {
	case 0:
		return ModeNatural
	case 2:
		return ModeManual
	default:
		return ModeRoundRobin
	}
}

func cloneRoom(src *Room) *Room {
	if src == nil {
		return nil
	}
	dst := *src
	if src.Members != nil {
		dst.Members = append([]string(nil), src.Members...)
	}
	if src.Worlds != nil {
		dst.Worlds = append([]string(nil), src.Worlds...)
	}
	if src.Agents != nil {
		dst.Agents = make([]AgentParticipant, len(src.Agents))
		for i, a := range src.Agents {
			if a.Worlds != nil {
				a.Worlds = append([]string(nil), a.Worlds...)
			}
			dst.Agents[i] = a
		}
	}
	return &dst
}
