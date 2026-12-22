package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	syncpkg "voidwaifu/internal/sync"
)

func (s *Server) registerExtensionRoutes(mux *http.ServeMux) {
	// CLI Execution Engine Status & Routing Table
	mux.HandleFunc("GET /api/v1/engines", s.handleEngineStatus)

	// Multi-Agent Rooms (Group Conversations)
	mux.HandleFunc("GET /api/v1/rooms", s.handleListRooms)
	mux.HandleFunc("GET /api/v1/rooms/{id}", s.handleGetRoom)
	mux.HandleFunc("POST /api/v1/rooms/save", s.handleSaveRoom)
	mux.HandleFunc("POST /api/v1/rooms/delete", s.handleDeleteRoom)
	mux.HandleFunc("GET /api/v1/rooms/{id}/messages", s.handleGetRoomMessages)
	mux.HandleFunc("POST /api/v1/rooms/{id}/clear", s.handleClearRoomMessages)
	mux.HandleFunc("POST /api/v1/rooms/{id}/run", s.handleRunRoom)

	// Google Cloud Zero-Knowledge Encrypted Sync
	mux.HandleFunc("GET /api/v1/sync/status", s.handleSyncStatus)
	mux.HandleFunc("POST /api/v1/sync/configure", s.handleSyncConfigure)
	mux.HandleFunc("POST /api/v1/sync/init", s.handleSyncInit)
	mux.HandleFunc("POST /api/v1/sync/unlock", s.handleSyncUnlock)
	mux.HandleFunc("POST /api/v1/sync/lock", s.handleSyncLock)
	mux.HandleFunc("POST /api/v1/sync/push", s.handleSyncPush)
	mux.HandleFunc("POST /api/v1/sync/pull", s.handleSyncPull)
	mux.HandleFunc("POST /api/v1/sync/sync", s.handleSyncBidirectional)
	mux.HandleFunc("POST /api/v1/sync/rotate", s.handleSyncRotate)
	mux.HandleFunc("GET /api/v1/sync/audit", s.handleSyncAudit)

	// Vendored PocketAgent In-Place Bridge
	mux.HandleFunc("GET /api/v1/pocketagent/status", s.handlePAStatus)
	mux.HandleFunc("GET /api/v1/pocketagent/config", s.handlePAGetConfig)
	mux.HandleFunc("POST /api/v1/pocketagent/config", s.handlePASaveConfig)
	mux.HandleFunc("POST /api/v1/pocketagent/init", s.handlePAInitConfig)
	mux.HandleFunc("POST /api/v1/pocketagent/start", s.handlePAStart)
	mux.HandleFunc("POST /api/v1/pocketagent/stop", s.handlePAStop)
	mux.HandleFunc("GET /api/v1/pocketagent/logs", s.handlePALogs)

	// Built-In Natural-Language AI Control Agent & Live UI Event Bus
	mux.HandleFunc("GET /api/v1/agent/spec", s.handleAgentSpec)
	mux.HandleFunc("POST /api/v1/agent/run", s.handleAgentRun)
	mux.HandleFunc("GET /api/v1/events", s.handleLiveEvents)

	// SillyTavern Auto-Scan & Safe Migration
	mux.HandleFunc("GET /api/v1/migrate/scan", s.handleMigrateScan)
	mux.HandleFunc("POST /api/v1/migrate/import", s.handleMigrateImport)
	mux.HandleFunc("POST /api/v1/migrate/dismiss", s.handleMigrateDismiss)
}

// --- CLI Engine Status ---

func (s *Server) handleEngineStatus(w http.ResponseWriter, r *http.Request) {
	detected := llm.DetectCLIProviders()
	drivers := multiagent.DetectAvailableDrivers()
	writeJSON(w, http.StatusOK, map[string]any{
		"cli_only":    true,
		"direct_http": false,
		"detected":    detected,
		"drivers":     drivers,
		"routing": map[string]string{
			"openai":     "codex",
			"codex":      "codex",
			"openrouter": "codex",
			"deepseek":   "codex",
			"custom":     "codex",
			"anthropic":  "claude",
			"claude":     "claude",
			"grok":       "grok",
			"xai":        "grok",
			"google":     "agy",
			"gemini":     "agy",
			"agy":        "agy",
		},
	})
}

// --- Multi-Agent Rooms ---

func (s *Server) handleListRooms(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	rooms, err := s.rooms.ListRooms()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to list rooms")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rooms":   rooms,
		"drivers": multiagent.DetectAvailableDrivers(),
	})
}

func (s *Server) handleGetRoom(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "room id is required")
		return
	}
	room, err := s.rooms.GetRoom(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, "room not found")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, room)
}

func (s *Server) handleSaveRoom(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	var room multiagent.Room
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &room); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := s.rooms.SaveRoom(&room)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	var req struct {
		ID         string `json:"id"`
		DeleteChat bool   `json:"delete_chat"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSONError(w, http.StatusBadRequest, "room id is required")
		return
	}
	if err := s.rooms.DeleteRoom(req.ID, req.DeleteChat); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetRoomMessages(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	header, msgs, err := s.rooms.GetRoomMessages(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, "room not found")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"header":   header,
		"messages": msgs,
	})
}

func (s *Server) handleClearRoomMessages(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.rooms.ClearRoomMessages(id); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRunRoom(w http.ResponseWriter, r *http.Request) {
	if s.rooms == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "multi-agent orchestrator unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "room id is required")
		return
	}

	var req struct {
		multiagent.RunOptions
		Stream *bool `json:"stream,omitempty"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.RunOptions.RoomID = id

	stream := true
	if req.Stream != nil {
		stream = *req.Stream
	}

	if !stream {
		res, err := s.rooms.Run(r.Context(), req.RunOptions, nil)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	writeEvent := func(ev multiagent.RoomEvent) {
		payload, err := json.Marshal(ev)
		if err != nil {
			return
		}
		evType := ev.Type
		if evType == "" {
			evType = "message"
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, payload)
		flusher.Flush()
	}

	_, err := s.rooms.Run(r.Context(), req.RunOptions, writeEvent)
	if err != nil && r.Context().Err() == nil {
		// Error event was already emitted by Run, flush final newline safety
		flusher.Flush()
	}
}

// --- Google Cloud Encrypted Sync ---

func (s *Server) handleSyncStatus(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.syncMgr.Status())
}

func (s *Server) handleSyncConfigure(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	var cfg syncpkg.SyncConfig
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &cfg); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.syncMgr.Configure(cfg); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.syncMgr.Status(),
	})
}

func (s *Server) handleSyncInit(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	recoveryKey, status, err := s.syncMgr.InitVault(r.Context(), req.Passphrase)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"recovery_key": recoveryKey,
		"status":       status,
	})
}

func (s *Server) handleSyncUnlock(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	var req struct {
		Passphrase  string `json:"passphrase"`
		RecoveryKey string `json:"recovery_key"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	status, err := s.syncMgr.Unlock(r.Context(), req.Passphrase, req.RecoveryKey)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
	})
}

func (s *Server) handleSyncLock(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	s.syncMgr.Lock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.syncMgr.Status(),
	})
}

func (s *Server) handleSyncPush(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	stats, err := s.syncMgr.Push(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleSyncPull(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	stats, err := s.syncMgr.Pull(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleSyncBidirectional(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	stats, err := s.syncMgr.Sync(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleSyncRotate(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	var req struct {
		PurgePrior bool `json:"purge_prior"`
	}
	_ = decodeJSONBody(w, r, maxJSONBodyBytes, &req)
	status, err := s.syncMgr.RotateEpoch(r.Context(), req.PurgePrior)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
	})
}

func (s *Server) handleSyncAudit(w http.ResponseWriter, r *http.Request) {
	if s.syncMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "sync manager unavailable")
		return
	}
	report, err := s.syncMgr.AuditSecurity(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// --- Vendored PocketAgent Bridge ---

func (s *Server) handlePAStatus(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.paMgr.Status())
}

func (s *Server) handlePAGetConfig(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	content, exists, err := s.paMgr.GetConfigYAML()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"content": content,
		"exists":  exists,
		"path":    s.paMgr.ConfigPath(),
	})
}

func (s *Server) handlePASaveConfig(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	var req struct {
		Content string `json:"content"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.paMgr.SaveConfigYAML(req.Content); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"path": s.paMgr.ConfigPath(),
	})
}

func (s *Server) handlePAInitConfig(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	var req struct {
		Force bool `json:"force"`
	}
	_ = decodeJSONBody(w, r, maxJSONBodyBytes, &req)
	cfgPath, err := s.paMgr.InitDefaultConfig(req.Force)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	content, _, _ := s.paMgr.GetConfigYAML()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"path":    cfgPath,
		"content": content,
	})
}

func (s *Server) handlePAStart(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	status, err := s.paMgr.Start(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handlePAStop(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	status, err := s.paMgr.Stop()
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handlePALogs(w http.ResponseWriter, r *http.Request) {
	if s.paMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "pocketagent bridge unavailable")
		return
	}
	lines := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("lines")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			lines = n
		}
	}
	out, err := s.paMgr.TailLogs(lines)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lines": out,
	})
}

// --- Built-In Natural-Language AI Control Agent & Live UI Event Bus ---

func (s *Server) handleAgentSpec(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, agent.BuildAPISpec())
}

func (s *Server) handleAgentRun(w http.ResponseWriter, r *http.Request) {
	if s.agentCtrl == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "control agent unavailable")
		return
	}

	var req struct {
		agent.RunRequest
		Stream *bool `json:"stream,omitempty"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeJSONError(w, http.StatusBadRequest, "prompt is required")
		return
	}

	stream := true
	if req.Stream != nil {
		stream = *req.Stream
	}
	if !stream {
		res, err := s.agentCtrl.Run(r.Context(), req.RunRequest, nil)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	writeEvent := func(ev agent.AgentEvent) {
		payload, err := json.Marshal(ev)
		if err != nil {
			return
		}
		evType := ev.Type
		if evType == "" {
			evType = "message"
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, payload)
		flusher.Flush()
	}

	_, err := s.agentCtrl.Run(r.Context(), req.RunRequest, writeEvent)
	if err != nil && r.Context().Err() == nil {
		flusher.Flush()
	}
}

func (s *Server) handleLiveEvents(w http.ResponseWriter, r *http.Request) {
	if s.eventBus == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "event bus unavailable")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ch, cancel := s.eventBus.Subscribe()
	defer cancel()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

// liveBroadcastMiddleware notifies connected browsers whenever an external mutating API call succeeds.
func (s *Server) liveBroadcastMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.eventBus == nil || r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		resources := agent.ResourcesForAPIPath(r.Method, r.URL.Path)
		if len(resources) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status >= 200 && rec.status < 300 {
			s.eventBus.Publish(agent.LiveEvent{
				Type:      "resource.changed",
				Resources: resources,
				Payload: map[string]any{
					"path": r.URL.Path,
				},
			})
		}
	})
}

// --- SillyTavern Auto-Scan & Safe Non-Destructive Import ---

func (s *Server) handleMigrateScan(w http.ResponseWriter, r *http.Request) {
	dataRoot := s.cfg.DataRoot
	handle := compat.DefaultUserHandle
	if s.store != nil && s.store.Dirs != nil && s.store.Dirs.Handle != "" {
		handle = s.store.Dirs.Handle
	}
	shouldPrompt := compat.ShouldPromptMigration(dataRoot, handle)
	candidates := compat.ScanSillyTavernDirs(dataRoot)
	if candidates == nil {
		candidates = []compat.SillyTavernCandidate{}
	}
	state, _ := compat.ReadMigrationState(dataRoot)
	writeJSON(w, http.StatusOK, map[string]any{
		"should_prompt": shouldPrompt && len(candidates) > 0,
		"candidates":    candidates,
		"state":         state,
	})
}

func (s *Server) handleMigrateImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourcePath     string `json:"source_path"`
		IncludeSecrets *bool  `json:"include_secrets,omitempty"`
		Overwrite      bool   `json:"overwrite,omitempty"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	includeSecrets := true
	if req.IncludeSecrets != nil {
		includeSecrets = *req.IncludeSecrets
	}
	handle := compat.DefaultUserHandle
	if s.store != nil && s.store.Dirs != nil && s.store.Dirs.Handle != "" {
		handle = s.store.Dirs.Handle
	}
	res, err := compat.ImportSillyTavernData(req.SourcePath, s.cfg.DataRoot, handle, compat.ImportOptions{
		IncludeSecrets: includeSecrets,
		Overwrite:      req.Overwrite,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.eventBus != nil {
		s.eventBus.Publish(agent.LiveEvent{
			Type:      "resource.changed",
			Resources: []string{"characters", "chats", "worlds", "presets", "rooms", "settings", "secrets", "extensions"},
			Payload:   res,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
	})
}

func (s *Server) handleMigrateDismiss(w http.ResponseWriter, r *http.Request) {
	if err := compat.DismissMigration(s.cfg.DataRoot); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
