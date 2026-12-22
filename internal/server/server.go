package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	"voidwaifu/internal/stplugins"
	syncpkg "voidwaifu/internal/sync"
	"voidwaifu/web"
)

const (
	maxJSONBodyBytes   = 8 << 20  // 8 MiB for general JSON endpoints
	maxUploadBodyBytes = 16 << 20 // 16 MiB for character/image/world uploads
	maxChatBodyBytes   = 32 << 20 // 32 MiB for large chat saves/appends
)

var pngMagic = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// Options configures a VoidWaifu HTTP + SSE server instance.
type Options struct {
	Config          *config.Config
	Store           *compat.Store
	Engine          *engine.Engine
	Rooms           *multiagent.Orchestrator
	Sync            *syncpkg.Manager
	PocketAgent     *pocketagent.Manager
	Extensions      *stplugins.ExtensionManager
	ServerPlugins   *stplugins.ServerPluginManager
	DevWebDir       string
	OpenBrowserFunc func(targetURL, browserApp string) error
}

type staticAsset struct {
	raw          []byte
	br           []byte
	gz           []byte
	etag         string
	contentType  string
	cacheControl string
	compressible bool
}

// Server serves the VoidWaifu HTTP API, SSE streaming endpoints, and embedded web UI.
type Server struct {
	cfg         *config.Config
	store       *compat.Store
	engine      *engine.Engine
	llmClient   *llm.Client
	rooms       *multiagent.Orchestrator
	syncMgr       *syncpkg.Manager
	paMgr         *pocketagent.Manager
	extMgr        *stplugins.ExtensionManager
	serverPlugins *stplugins.ServerPluginManager
	eventBus      *agent.EventBus
	agentCtrl       *agent.Controller
	devWebDir       string
	openBrowserFunc func(targetURL, browserApp string) error
	startTime       time.Time
	handler         http.Handler
	staticOnce  sync.Once
	staticCache map[string]*staticAsset
}

// New constructs a configured VoidWaifu Server with all security, compression, API, and UI routes wired.
func New(opts Options) *Server {
	cfg := opts.Config
	if cfg == nil {
		cfg = config.DefaultConfig()
	}

	var llmClient *llm.Client
	if opts.Engine != nil && opts.Engine.LLM != nil {
		llmClient = opts.Engine.LLM
	} else {
		proxyURL := ""
		if cfg.RequestProxyEnabled {
			proxyURL = cfg.RequestProxyURL
		}
		llmClient = llm.NewClient(proxyURL)
	}

	rooms := opts.Rooms
	if rooms == nil && opts.Engine != nil {
		rooms = multiagent.NewOrchestrator(opts.Engine)
	}
	syncMgr := opts.Sync
	if syncMgr == nil && opts.Store != nil && opts.Store.Dirs != nil {
		syncMgr = syncpkg.NewManager(opts.Store.Dirs.Root)
	}
	paMgr := opts.PocketAgent
	if paMgr == nil {
		exePath, _ := os.Executable()
		paMgr = pocketagent.NewManager(cfg.DataRoot, exePath)
	}

	extMgr := opts.Extensions
	if extMgr == nil {
		localExtDir := filepath.Join(cfg.DataRoot, compat.DefaultUserHandle, "extensions")
		if opts.Store != nil && opts.Store.Dirs != nil && opts.Store.Dirs.Extensions != "" {
			localExtDir = opts.Store.Dirs.Extensions
		}
		globalExtDir := filepath.Join(cfg.DataRoot, "extensions")
		extMgr = stplugins.NewExtensionManager(localExtDir, globalExtDir)
	}

	serverPlugins := opts.ServerPlugins
	if serverPlugins == nil {
		dirs := []string{}
		if pDir := strings.TrimSpace(cfg.ServerPluginsDir); pDir != "" {
			if !filepath.IsAbs(pDir) {
				if abs, err := filepath.Abs(pDir); err == nil {
					pDir = abs
				}
			}
			dirs = append(dirs, pDir)
		}
		dataPlugins := filepath.Join(cfg.DataRoot, "plugins")
		if len(dirs) == 0 || dirs[0] != dataPlugins {
			dirs = append(dirs, dataPlugins)
		}
		serverPlugins = stplugins.NewServerPluginManager(dirs, cfg.EnableServerPlugins)
	}

	eventBus := agent.NewEventBus()

	s := &Server{
		cfg:             cfg,
		store:           opts.Store,
		engine:          opts.Engine,
		llmClient:       llmClient,
		rooms:           rooms,
		syncMgr:         syncMgr,
		paMgr:           paMgr,
		extMgr:          extMgr,
		serverPlugins:   serverPlugins,
		eventBus:        eventBus,
		devWebDir:       strings.TrimSpace(opts.DevWebDir),
		openBrowserFunc: opts.OpenBrowserFunc,
		startTime:       time.Now(),
	}
	if s.openBrowserFunc == nil {
		s.openBrowserFunc = OpenBrowserURL
	}
	handlerGetter := func() http.Handler {
		return s.handler
	}
	s.agentCtrl = agent.NewController(llmClient, eventBus, handlerGetter)
	if s.engine != nil {
		s.engine.EventBus = eventBus
		s.engine.APIHandler = handlerGetter
	}

	if s.devWebDir == "" {
		s.initStaticCache()
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)

	optionsHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			if strings.HasPrefix(r.URL.Path, "/api/plugins/") {
				w.Header().Set("Allow", pluginAllowedMethods)
			} else {
				w.Header().Set("Allow", allowedMethods)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mux.ServeHTTP(w, r)
	})

	limiter := NewRateLimiter(300, 600)

	var h http.Handler = optionsHandler
	h = s.liveBroadcastMiddleware(h)
	h = CompressionMiddleware(h)
	h = CSRFGuard(h)
	h = BasicAuth(cfg)(h)
	h = limiter.Middleware(h)
	h = IPWhitelist(cfg)(h)
	h = SecurityHeaders(h)
	s.handler = h

	return s
}

// Handler returns the composed http.Handler for direct use in servers or httptest.NewServer.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Close releases background sidecar resources (such as the optional Node.js server plugin host).
func (s *Server) Close() error {
	if s.serverPlugins != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		return s.serverPlugins.Stop(ctx)
	}
	return nil
}

// ListenAndServe binds the configured TCP address, prints the VoidWaifu startup banner,
// and serves until ctx is cancelled, then performs a graceful shutdown.
func (s *Server) ListenAndServe(ctx context.Context) error {
	host := strings.TrimSpace(s.cfg.Host)
	if host == "" {
		if s.cfg.Listen {
			host = "0.0.0.0"
		} else {
			host = "127.0.0.1"
		}
	}
	addr := net.JoinHostPort(host, strconv.Itoa(s.cfg.Port))

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		// WriteTimeout is intentionally 0 so long-running SSE /api/v1/generate streams never abort prematurely.
	}

	displayHost := host
	if displayHost == "0.0.0.0" || displayHost == "::" {
		displayHost = "127.0.0.1"
	}
	actualPort := strconv.Itoa(s.cfg.Port)
	if _, p, err := net.SplitHostPort(ln.Addr().String()); err == nil && p != "" {
		actualPort = p
	}
	listenURL := fmt.Sprintf("http://%s", net.JoinHostPort(displayHost, actualPort))
	startupDur := time.Since(s.startTime).Round(time.Microsecond)

	ver := config.GetVersion()
	revSuffix := ""
	if ver.GitRevision != "" {
		revSuffix = " (" + ver.GitRevision + ")"
	}
	fmt.Printf("\n  %s v%s%s\n", config.AppName, config.AppVersion, revSuffix)
	fmt.Printf("  Listening:  %s (bound %s)\n", listenURL, ln.Addr().String())
	fmt.Printf("  Data root:  %s\n", s.cfg.DataRoot)
	if s.devWebDir != "" {
		fmt.Printf("  Web UI:     dev disk (%s)\n", s.devWebDir)
	}
	fmt.Printf("  Ready in:   %s\n\n", startupDur)

	if s.serverPlugins != nil && s.cfg.EnableServerPlugins {
		go func() {
			if err := s.serverPlugins.Start(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintf(os.Stderr, "  Server plugins sidecar warning: %v\n", err)
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	if launchOK, _ := ShouldAutoLaunchBrowser(s.cfg); launchOK {
		launchURL := ResolveBrowserLaunchURL(s.cfg, ln.Addr().String())
		browserName := strings.TrimSpace(s.cfg.BrowserLaunchBrowser)
		if browserName == "" {
			browserName = "default"
		}
		fmt.Printf("  Launching in browser (%s): %s\n\n", browserName, launchURL)
		opener := s.openBrowserFunc
		go func() {
			if err := opener(launchURL, browserName); err != nil {
				fmt.Fprintf(os.Stderr, "  Failed to launch browser automatically (%v). Open %s manually.\n", err, launchURL)
			}
		}()
	}

	select {
	case serveErr := <-errCh:
		return serveErr
	case <-ctx.Done():
		// Cancel all long-lived SSE streams & keep-alive connections immediately so Ctrl+C exits in milliseconds.
		httpSrv.SetKeepAlivesEnabled(false)
		if s.eventBus != nil {
			s.eventBus.Close()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if s.serverPlugins != nil {
			_ = s.serverPlugins.Stop(shutdownCtx)
		}
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close()
		}
		return <-errCh
	}
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// System
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/version", s.handleVersion)

	// Settings & secrets
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("POST /api/v1/settings", s.handlePatchSettings)
	mux.HandleFunc("GET /api/v1/secrets", s.handleListSecrets)
	mux.HandleFunc("POST /api/v1/secrets", s.handleSetSecret)
	mux.HandleFunc("POST /api/v1/secrets/set", s.handleSetSecret)
	mux.HandleFunc("POST /api/v1/secrets/delete", s.handleDeleteSecret)

	// Characters
	mux.HandleFunc("GET /api/v1/characters", s.handleListCharacters)
	mux.HandleFunc("GET /api/v1/characters/{avatar}", s.handleGetCharacter)
	mux.HandleFunc("POST /api/v1/characters/save", s.handleSaveCharacter)
	mux.HandleFunc("POST /api/v1/characters/import", s.handleImportCharacter)
	mux.HandleFunc("POST /api/v1/characters/delete", s.handleDeleteCharacter)
	mux.HandleFunc("GET /api/v1/characters/{avatar}/avatar", s.handleCharacterAvatar)
	mux.HandleFunc("GET /api/v1/characters/{avatar}/thumb", s.handleCharacterThumb)
	mux.HandleFunc("GET /api/v1/characters/{avatar}/export", s.handleCharacterExport)

	// Chats
	mux.HandleFunc("GET /api/v1/chats", s.handleListChats)
	mux.HandleFunc("GET /api/v1/chats/get", s.handleGetChat)
	mux.HandleFunc("POST /api/v1/chats/create", s.handleCreateChat)
	mux.HandleFunc("POST /api/v1/chats/save", s.handleSaveChat)
	mux.HandleFunc("POST /api/v1/chats/append", s.handleAppendChat)
	mux.HandleFunc("POST /api/v1/chats/delete", s.handleDeleteChat)
	mux.HandleFunc("POST /api/v1/chats/rename", s.handleRenameChat)
	mux.HandleFunc("GET /api/v1/chats/search", s.handleSearchChats)

	// World Info (canonical /worldinfo and /worlds UI aliases)
	mux.HandleFunc("GET /api/v1/worldinfo", s.handleListWorlds)
	mux.HandleFunc("GET /api/v1/worldinfo/{name}", s.handleGetWorld)
	mux.HandleFunc("POST /api/v1/worldinfo/save", s.handleSaveWorld)
	mux.HandleFunc("POST /api/v1/worldinfo/delete", s.handleDeleteWorld)
	mux.HandleFunc("POST /api/v1/worldinfo/scan", s.handleScanWorld)
	mux.HandleFunc("GET /api/v1/worlds", s.handleListWorlds)
	mux.HandleFunc("GET /api/v1/worlds/{name}", s.handleGetWorld)
	mux.HandleFunc("POST /api/v1/worlds/save", s.handleSaveWorld)
	mux.HandleFunc("POST /api/v1/worlds/delete", s.handleDeleteWorld)
	mux.HandleFunc("POST /api/v1/worlds/scan", s.handleScanWorld)

	// Presets (canonical /presets/openai/* and /presets/* UI aliases)
	mux.HandleFunc("GET /api/v1/presets", s.handleListPresets)
	mux.HandleFunc("GET /api/v1/presets/openai/{name}", s.handleGetOpenAIPreset)
	mux.HandleFunc("POST /api/v1/presets/openai/save", s.handleSaveOpenAIPreset)
	mux.HandleFunc("POST /api/v1/presets/openai/delete", s.handleDeleteOpenAIPreset)
	mux.HandleFunc("GET /api/v1/presets/{name}", s.handleGetOpenAIPreset)
	mux.HandleFunc("POST /api/v1/presets/save", s.handleSaveOpenAIPreset)
	mux.HandleFunc("POST /api/v1/presets/delete", s.handleDeleteOpenAIPreset)

	// LLM, Prompt preview, Generation
	mux.HandleFunc("POST /api/v1/llm/models", s.handleListLLMModels)
	mux.HandleFunc("POST /api/v1/models", s.handleListLLMModels)
	mux.HandleFunc("POST /api/v1/prompt/preview", s.handlePromptPreview)
	mux.HandleFunc("POST /api/v1/generate", s.handleGenerate)
	mux.HandleFunc("POST /api/v1/chat/generate", s.handleGenerate)

	// Extended subsystems: CLI engine routing, Multi-Agent Rooms, Encrypted Cloud Sync, PocketAgent Bridge
	s.registerExtensionRoutes(mux)

	// SillyTavern Browser Extension & Server Plugin Compatibility Layer
	s.registerSillyTavernCompatRoutes(mux)

	// Catch unmatched POST /api/ paths cleanly with JSON 404
	mux.HandleFunc("POST /api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "endpoint not found")
	})

	// Embedded / dev static Web UI + SPA fallback
	mux.HandleFunc("GET /", s.handleStatic)
}

// ---------------------------------------------------------------------------
// System, Settings & Secrets handlers
// ---------------------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	userHandle := ""
	if s.store != nil && s.store.Dirs != nil {
		userHandle = s.store.Dirs.Handle
	}
	cwd, _ := os.Getwd()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"status":    "ok",
		"name":      config.AppName,
		"version":   config.AppVersion,
		"uptime_ms": time.Since(s.startTime).Milliseconds(),
		"data_root": s.cfg.DataRoot,
		"cwd":       cwd,
		"user":      userHandle,
	})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	v := config.GetVersion()
	writeJSON(w, http.StatusOK, struct {
		config.VersionInfo
		VersionString string `json:"version"`
	}{
		VersionInfo:   v,
		VersionString: v.Version,
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	settings, err := s.store.Presets.GetSettings()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var patch map[string]any
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &patch); err != nil {
		writeDecodeError(w, err)
		return
	}
	if patch == nil {
		patch = map[string]any{}
	}
	updated, err := s.store.Presets.PatchSettings(patch)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Secrets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	summaries, err := s.store.Secrets.ListSummaries()
	if err != nil {
		writeError(w, err)
		return
	}
	if summaries == nil {
		summaries = []compat.SecretSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"secrets": summaries,
	})
}

func (s *Server) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Secrets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Key   string `json:"key"`
		Value string `json:"value"`
		Label string `json:"label"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "key is required")
		return
	}
	if err := s.store.Secrets.Set(key, req.Value, strings.TrimSpace(req.Label)); err != nil {
		writeError(w, err)
		return
	}
	summaries, err := s.store.Secrets.ListSummaries()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"secrets": summaries,
	})
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Secrets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSONError(w, http.StatusBadRequest, "key is required")
		return
	}
	if err := s.store.Secrets.Delete(key); err != nil {
		writeError(w, err)
		return
	}
	summaries, err := s.store.Secrets.ListSummaries()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"secrets": summaries,
	})
}

// ---------------------------------------------------------------------------
// Character handlers
// ---------------------------------------------------------------------------

func (s *Server) handleListCharacters(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	cards, err := s.store.Characters.List()
	if err != nil {
		writeError(w, err)
		return
	}
	if cards == nil {
		cards = []*compat.CharacterCard{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"characters": cards,
	})
}

func (s *Server) handleGetCharacter(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	avatar := strings.TrimSpace(r.PathValue("avatar"))
	if avatar == "" {
		writeJSONError(w, http.StatusBadRequest, "avatar is required")
		return
	}
	card, err := s.store.Characters.Get(avatar)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}

func (s *Server) handleSaveCharacter(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	raw, err := readLimitedBody(w, r, maxUploadBodyBytes)
	if err != nil {
		writeDecodeError(w, err)
		return
	}

	var probe struct {
		Card         json.RawMessage `json:"card"`
		Character    json.RawMessage `json:"character"`
		PNGBase64    string          `json:"png_base64"`
		AvatarBase64 string          `json:"avatar_base64"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	cardBytes := raw
	if len(bytes.TrimSpace(probe.Card)) > 0 && !bytes.Equal(bytes.TrimSpace(probe.Card), []byte("null")) {
		cardBytes = probe.Card
	} else if len(bytes.TrimSpace(probe.Character)) > 0 && !bytes.Equal(bytes.TrimSpace(probe.Character), []byte("null")) {
		cardBytes = probe.Character
	}

	var card compat.CharacterCard
	if err := json.Unmarshal(cardBytes, &card); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid character card JSON")
		return
	}

	var pngBytes []byte
	b64 := strings.TrimSpace(probe.PNGBase64)
	if b64 == "" {
		b64 = strings.TrimSpace(probe.AvatarBase64)
	}
	if b64 != "" {
		if idx := strings.Index(b64, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(b64[:idx]), "data:") {
			b64 = b64[idx+1:]
		}
		decoded, decErr := base64.StdEncoding.DecodeString(b64)
		if decErr != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid base64 image data")
			return
		}
		pngBytes = decoded
	}

	saved, err := s.store.Characters.Save(&card, pngBytes)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleImportCharacter(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)

	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxUploadBodyBytes); err != nil {
			writeDecodeError(w, err)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}

		file, header, err := r.FormFile("file")
		if err != nil {
			file, header, err = r.FormFile("avatar")
		}
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "missing multipart file field")
			return
		}
		defer file.Close()

		data, err := io.ReadAll(io.LimitReader(file, maxUploadBodyBytes+1))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "failed to read uploaded file")
			return
		}
		if int64(len(data)) > maxUploadBodyBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "uploaded file exceeds 16 MiB limit")
			return
		}

		filename := "imported.png"
		if header != nil && strings.TrimSpace(header.Filename) != "" {
			filename = header.Filename
		}

		saved, importErr := s.importCharacterBytes(filename, data)
		if importErr != nil {
			writeError(w, importErr)
			return
		}
		writeJSON(w, http.StatusOK, saved)
		return
	}

	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeDecodeError(w, err)
		return
	}
	if len(data) == 0 {
		writeJSONError(w, http.StatusBadRequest, "empty request body")
		return
	}

	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	if filename == "" {
		filename = strings.TrimSpace(r.Header.Get("X-Filename"))
	}
	if filename == "" {
		filename = "imported.png"
	}

	saved, importErr := s.importCharacterBytes(filename, data)
	if importErr != nil {
		writeError(w, importErr)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) importCharacterBytes(filename string, data []byte) (*compat.CharacterCard, error) {
	if len(data) >= len(pngMagic) && bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return s.store.Characters.ImportPNG(filename, data)
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		// Check if wrapper JSON carrying base64 PNG
		var wrapper struct {
			Filename  string `json:"filename"`
			PNGBase64 string `json:"png_base64"`
		}
		if json.Unmarshal(trimmed, &wrapper) == nil && strings.TrimSpace(wrapper.PNGBase64) != "" {
			b64 := strings.TrimSpace(wrapper.PNGBase64)
			if idx := strings.Index(b64, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(b64[:idx]), "data:") {
				b64 = b64[idx+1:]
			}
			pngBytes, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return nil, fmt.Errorf("invalid png_base64: %w", err)
			}
			fname := strings.TrimSpace(wrapper.Filename)
			if fname == "" {
				fname = filename
			}
			return s.store.Characters.ImportPNG(fname, pngBytes)
		}

		var card compat.CharacterCard
		if err := json.Unmarshal(trimmed, &card); err != nil {
			return nil, fmt.Errorf("invalid character JSON: %w", err)
		}
		return s.store.Characters.Save(&card, nil)
	}

	return nil, errors.New("unsupported import format: expected PNG card or JSON")
}

func (s *Server) handleDeleteCharacter(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Avatar      string `json:"avatar"`
		Character   string `json:"character"`
		DeleteChats bool   `json:"delete_chats"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	avatar := firstNonEmpty(req.Avatar, req.Character)
	if avatar == "" {
		writeJSONError(w, http.StatusBadRequest, "avatar is required")
		return
	}
	if err := s.store.Characters.Delete(avatar, req.DeleteChats); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCharacterAvatar(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	avatar := strings.TrimSpace(r.PathValue("avatar"))
	p, err := s.store.Characters.AvatarPath(avatar)
	if err != nil {
		writeError(w, err)
		return
	}
	serveDiskPNGWithETag(w, r, p, "public, max-age=3600")
}

func (s *Server) handleCharacterThumb(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	avatar := strings.TrimSpace(r.PathValue("avatar"))
	p, err := s.store.Characters.ThumbnailPath(avatar)
	if err != nil {
		writeError(w, err)
		return
	}
	serveDiskPNGWithETag(w, r, p, "public, max-age=86400")
}

func (s *Server) handleCharacterExport(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	avatar := strings.TrimSpace(r.PathValue("avatar"))
	p, err := s.store.Characters.AvatarPath(avatar)
	if err != nil {
		writeError(w, err)
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		writeError(w, err)
		return
	}

	downloadName := compat.SanitizeFilename(filepath.Base(p))
	if !strings.HasSuffix(strings.ToLower(downloadName), ".png") {
		downloadName += ".png"
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, downloadName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func serveDiskPNGWithETag(w http.ResponseWriter, r *http.Request, filePath string, cacheControl string) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		writeError(w, err)
		return
	}
	etag := computeStrongETag(data)
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// ---------------------------------------------------------------------------
// Chat handlers
// ---------------------------------------------------------------------------

func (s *Server) handleListChats(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	char := firstNonEmpty(r.URL.Query().Get("character"), r.URL.Query().Get("avatar"))
	if char == "" {
		writeJSONError(w, http.StatusBadRequest, "character query parameter is required")
		return
	}
	chats, err := s.store.Chats.ListChats(char)
	if err != nil {
		writeError(w, err)
		return
	}
	if chats == nil {
		chats = []compat.ChatFileInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chats": chats,
	})
}

func (s *Server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	char := firstNonEmpty(r.URL.Query().Get("character"), r.URL.Query().Get("avatar"))
	file := firstNonEmpty(r.URL.Query().Get("file"), r.URL.Query().Get("chat_file"))
	if char == "" || file == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file query parameters are required")
		return
	}
	res, err := s.store.Chats.GetChat(char, file)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Character          string   `json:"character"`
		Avatar             string   `json:"avatar"`
		UserName           string   `json:"user_name"`
		CharName           string   `json:"char_name"`
		FirstMes           string   `json:"first_mes"`
		AlternateGreetings []string `json:"alternate_greetings"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	char := firstNonEmpty(req.Character, req.Avatar)
	if char == "" {
		writeJSONError(w, http.StatusBadRequest, "character is required")
		return
	}

	userName := strings.TrimSpace(req.UserName)
	if userName == "" && s.store.Presets != nil {
		if settings, err := s.store.Presets.GetSettings(); err == nil {
			if n, ok := settings["name1"].(string); ok && strings.TrimSpace(n) != "" {
				userName = strings.TrimSpace(n)
			}
		}
	}
	if userName == "" {
		userName = "User"
	}

	charName := strings.TrimSpace(req.CharName)
	firstMes := req.FirstMes
	altGreetings := req.AlternateGreetings

	if (charName == "" || firstMes == "") && s.store.Characters != nil {
		if card, err := s.store.Characters.Get(char); err == nil && card != nil {
			if charName == "" {
				charName = card.Name
			}
			if firstMes == "" {
				firstMes = card.FirstMes
			}
			if len(altGreetings) == 0 && len(card.AlternateGreetings) > 0 {
				altGreetings = card.AlternateGreetings
			}
		}
	}
	if charName == "" {
		charName = strings.TrimSuffix(char, ".png")
	}

	res, err := s.store.Chats.CreateChat(char, userName, charName, firstMes, altGreetings)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSaveChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Character string               `json:"character"`
		Avatar    string               `json:"avatar"`
		File      string               `json:"file"`
		ChatFile  string               `json:"chat_file"`
		FileName  string               `json:"file_name"`
		Header    compat.ChatHeader    `json:"header"`
		Messages  []compat.ChatMessage `json:"messages"`
	}
	if err := decodeJSONBody(w, r, maxChatBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	char := firstNonEmpty(req.Character, req.Avatar)
	file := firstNonEmpty(req.File, req.ChatFile, req.FileName)
	if char == "" || file == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file are required")
		return
	}
	size, tailHash, err := s.store.Chats.SaveChat(char, file, req.Header, req.Messages)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"file":      file,
		"file_name": file,
		"file_size": size,
		"size":      size,
		"tail_hash": tailHash,
	})
}

func (s *Server) handleAppendChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Character        string               `json:"character"`
		Avatar           string               `json:"avatar"`
		File             string               `json:"file"`
		ChatFile         string               `json:"chat_file"`
		FileName         string               `json:"file_name"`
		ExpectedSize     int64                `json:"expected_size"`
		ExpectedTailHash string               `json:"expected_tail_hash"`
		Messages         []compat.ChatMessage `json:"messages"`
		NewMessages      []compat.ChatMessage `json:"new_messages"`
	}
	if err := decodeJSONBody(w, r, maxChatBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	char := firstNonEmpty(req.Character, req.Avatar)
	file := firstNonEmpty(req.File, req.ChatFile, req.FileName)
	if char == "" || file == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file are required")
		return
	}
	msgs := req.Messages
	if len(msgs) == 0 && len(req.NewMessages) > 0 {
		msgs = req.NewMessages
	}
	size, tailHash, err := s.store.Chats.AppendMessages(char, file, req.ExpectedSize, req.ExpectedTailHash, msgs)
	if err != nil {
		if errors.Is(err, compat.ErrIntegrityMismatch) {
			writeJSONError(w, http.StatusConflict, "chat file modified concurrently (integrity mismatch)")
			return
		}
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"file":      file,
		"file_name": file,
		"file_size": size,
		"size":      size,
		"tail_hash": tailHash,
	})
}

func (s *Server) handleDeleteChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Character string `json:"character"`
		Avatar    string `json:"avatar"`
		File      string `json:"file"`
		ChatFile  string `json:"chat_file"`
		FileName  string `json:"file_name"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	char := firstNonEmpty(req.Character, req.Avatar)
	file := firstNonEmpty(req.File, req.ChatFile, req.FileName)
	if char == "" || file == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file are required")
		return
	}
	if err := s.store.Chats.DeleteChat(char, file); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRenameChat(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Character string `json:"character"`
		Avatar    string `json:"avatar"`
		OldName   string `json:"old_name"`
		File      string `json:"file"`
		NewName   string `json:"new_name"`
		NewFile   string `json:"new_file"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	char := firstNonEmpty(req.Character, req.Avatar)
	oldName := firstNonEmpty(req.OldName, req.File)
	newName := firstNonEmpty(req.NewName, req.NewFile)
	if char == "" || oldName == "" || newName == "" {
		writeJSONError(w, http.StatusBadRequest, "character, old_name, and new_name are required")
		return
	}
	renamed, err := s.store.Chats.RenameChat(char, oldName, newName)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"file":      renamed,
		"file_name": renamed,
	})
}

func (s *Server) handleSearchChats(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	char := firstNonEmpty(r.URL.Query().Get("character"), r.URL.Query().Get("avatar"))
	limit := 50
	if ls := strings.TrimSpace(r.URL.Query().Get("limit")); ls != "" {
		if n, err := strconv.Atoi(ls); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	hits, err := s.store.Chats.SearchChats(char, q, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if hits == nil {
		hits = []compat.ChatSearchHit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query": q,
		"hits":  hits,
	})
}

// ---------------------------------------------------------------------------
// World Info handlers
// ---------------------------------------------------------------------------

func (s *Server) handleListWorlds(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	names, err := s.store.Worlds.List()
	if err != nil {
		writeError(w, err)
		return
	}
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"worlds": names,
	})
}

func (s *Server) handleGetWorld(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "world name is required")
		return
	}
	book, err := s.store.Worlds.Get(name)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, book)
}

func (s *Server) handleSaveWorld(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	raw, err := readLimitedBody(w, r, maxUploadBodyBytes)
	if err != nil {
		writeDecodeError(w, err)
		return
	}

	var envelope struct {
		Name string          `json:"name"`
		Book json.RawMessage `json:"book"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	bookBytes := raw
	if len(bytes.TrimSpace(envelope.Book)) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Book), []byte("null")) {
		bookBytes = envelope.Book
	} else if len(bytes.TrimSpace(envelope.Data)) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Data), []byte("null")) {
		bookBytes = envelope.Data
	}

	name := strings.TrimSpace(envelope.Name)
	book, err := compat.ParseWorldBookJSON(bookBytes, name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid world info JSON")
		return
	}
	if name == "" {
		name = strings.TrimSpace(book.Name)
	}
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "world name is required")
		return
	}
	if book.Name == "" {
		book.Name = name
	}

	if err := s.store.Worlds.Save(name, book); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"name": name,
		"book": book,
	})
}

func (s *Server) handleDeleteWorld(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "world name is required")
		return
	}
	if err := s.store.Worlds.Delete(name); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleScanWorld(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Worlds    []string        `json:"worlds"`
		Book      json.RawMessage `json:"book"`
		Character string          `json:"character"`
		Texts     []string        `json:"texts"`
		Text      string          `json:"text"`
		Messages  []struct {
			Content string `json:"content"`
			Mes     string `json:"mes"`
		} `json:"messages"`
		ScanDepth       int  `json:"scan_depth"`
		TokenBudget     int  `json:"token_budget"`
		CaseSensitive   bool `json:"case_sensitive"`
		MatchWholeWords bool `json:"match_whole_words"`
	}
	if err := decodeJSONBody(w, r, maxUploadBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}

	var books []*compat.WorldInfoBook
	// If an inline unsaved book payload is supplied (e.g., from the live UI editor), scan it directly.
	if trimmedBook := bytes.TrimSpace(req.Book); len(trimmedBook) > 0 && !bytes.Equal(trimmedBook, []byte("null")) {
		fallbackName := ""
		if len(req.Worlds) > 0 {
			fallbackName = req.Worlds[0]
		}
		if inlineBook, err := compat.ParseWorldBookJSON(trimmedBook, fallbackName); err == nil && inlineBook != nil {
			books = append(books, inlineBook)
		}
	}

	if len(books) == 0 {
		var char *compat.CharacterCard
		if strings.TrimSpace(req.Character) != "" && s.store.Characters != nil {
			if c, err := s.store.Characters.Get(req.Character); err == nil {
				char = c
			}
		}

		if s.engine != nil {
			books = s.engine.ResolveWorlds(char, req.Worlds)
		} else {
			for _, wn := range req.Worlds {
				if b, err := s.store.Worlds.Get(wn); err == nil && b != nil {
					books = append(books, b)
				}
			}
		}
	}

	texts := append([]string(nil), req.Texts...)
	if len(texts) == 0 && len(req.Messages) > 0 {
		for _, m := range req.Messages {
			if m.Content != "" {
				texts = append(texts, m.Content)
			} else if m.Mes != "" {
				texts = append(texts, m.Mes)
			}
		}
	}
	if len(texts) == 0 && req.Text != "" {
		texts = []string{req.Text}
	}

	matches := compat.ScanWorldInfo(books, texts, compat.WorldScanOptions{
		ScanDepth:       req.ScanDepth,
		TokenBudget:     req.TokenBudget,
		CaseSensitive:   req.CaseSensitive,
		MatchWholeWords: req.MatchWholeWords,
	})

	type scanMatchResponse struct {
		BookName   string                 `json:"book_name"`
		Entry      *compat.WorldInfoEntry `json:"entry"`
		MatchedKey string                 `json:"matched_key"`
		Tokens     int                    `json:"tokens"`
		UID        int                    `json:"uid"`
		Comment    string                 `json:"comment"`
		Content    string                 `json:"content"`
		Constant   bool                   `json:"constant"`
		Position   int                    `json:"position"`
		Order      int                    `json:"order"`
	}

	respMatches := make([]scanMatchResponse, 0, len(matches))
	totalTokens := 0
	for _, m := range matches {
		totalTokens += m.Tokens
		item := scanMatchResponse{
			BookName:   m.BookName,
			Entry:      m.Entry,
			MatchedKey: m.MatchedKey,
			Tokens:     m.Tokens,
		}
		if m.Entry != nil {
			item.UID = m.Entry.UID
			item.Comment = m.Entry.Comment
			item.Content = m.Entry.Content
			item.Constant = m.Entry.Constant
			item.Position = m.Entry.Position
			item.Order = m.Entry.Order
		}
		respMatches = append(respMatches, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"matches":      respMatches,
		"total_tokens": totalTokens,
		"token_budget": req.TokenBudget,
	})
}

// ---------------------------------------------------------------------------
// Preset handlers
// ---------------------------------------------------------------------------

func (s *Server) handleListPresets(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	openaiPresets, err := s.store.Presets.ListOpenAI()
	if err != nil {
		writeError(w, err)
		return
	}
	if openaiPresets == nil {
		openaiPresets = []string{}
	}

	categories := map[string][]string{}
	for _, cat := range []string{"instruct", "context", "sysprompt", "reasoning", "textgen"} {
		if items, catErr := s.store.Presets.ListCategory(cat); catErr == nil && items != nil {
			categories[cat] = items
		} else {
			categories[cat] = []string{}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"openai":     openaiPresets,
		"presets":    openaiPresets,
		"categories": categories,
	})
}

func (s *Server) handleGetOpenAIPreset(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "preset name is required")
		return
	}
	preset, err := s.store.Presets.GetOpenAI(name)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, preset.ToMap())
}

func (s *Server) handleSaveOpenAIPreset(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	raw, err := readLimitedBody(w, r, maxJSONBodyBytes)
	if err != nil {
		writeDecodeError(w, err)
		return
	}

	var envelope struct {
		Name   string          `json:"name"`
		Preset json.RawMessage `json:"preset"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	presetBytes := raw
	if len(bytes.TrimSpace(envelope.Preset)) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Preset), []byte("null")) {
		presetBytes = envelope.Preset
	} else if len(bytes.TrimSpace(envelope.Data)) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Data), []byte("null")) {
		presetBytes = envelope.Data
	}

	var preset compat.OpenAIPreset
	if err := json.Unmarshal(presetBytes, &preset); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid preset JSON")
		return
	}
	var rawMap map[string]any
	if err := json.Unmarshal(presetBytes, &rawMap); err == nil && rawMap != nil {
		preset.Raw = rawMap
	}

	name := strings.TrimSpace(envelope.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "preset name is required")
		return
	}
	if err := s.store.Presets.SaveOpenAI(name, &preset); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"name":   name,
		"preset": &preset,
	})
}

func (s *Server) handleDeleteOpenAIPreset(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "preset name is required")
		return
	}
	if err := s.store.Presets.DeleteOpenAI(name); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// LLM, Prompt Preview, and Streaming Generate handlers
// ---------------------------------------------------------------------------

func (s *Server) handleListLLMModels(w http.ResponseWriter, r *http.Request) {
	if s.llmClient == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "llm client unavailable")
		return
	}
	var req struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}

	provider := llm.NormalizeProvider(req.Provider)
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" && s.store != nil && s.store.Secrets != nil {
		if secretKey := llm.SecretKeyForProvider(provider); secretKey != "" {
			apiKey = s.store.Secrets.GetActive(secretKey)
		}
	}

	models, err := s.llmClient.ListModels(r.Context(), provider, strings.TrimSpace(req.BaseURL), apiKey)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if models == nil {
		models = []llm.ModelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider": provider,
		"models":   models,
	})
}

func (s *Server) handlePromptPreview(w http.ResponseWriter, r *http.Request) {
	if s.engine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var opts engine.ExecOptions
	if err := decodeJSONBody(w, r, maxUploadBodyBytes, &opts); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, _, _, _, err := s.engine.BuildPromptForTurn(opts)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	if s.engine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "engine unavailable")
		return
	}
	var opts engine.ExecOptions
	if err := decodeJSONBody(w, r, maxUploadBodyBytes, &opts); err != nil {
		writeDecodeError(w, err)
		return
	}

	stream := true
	if opts.Stream != nil {
		stream = *opts.Stream
	}
	opts.Stream = &stream

	if !stream {
		res, err := s.engine.RunTurn(r.Context(), opts, nil)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	flusher, canFlush := w.(http.Flusher)

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if canFlush {
		flusher.Flush()
	}

	var writeMu sync.Mutex
	errorEmitted := false
	writeSSE := func(ev engine.Event) {
		evType := strings.TrimSpace(ev.Type)
		if evType == "" {
			evType = "message"
		}
		if evType == "error" || evType == "turn.failed" {
			errorEmitted = true
		}
		payload, err := json.Marshal(ev)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, payload)
		if canFlush {
			flusher.Flush()
		}
	}

	_, err := s.engine.RunTurn(r.Context(), opts, writeSSE)
	if err != nil && !errorEmitted && r.Context().Err() == nil {
		writeSSE(engine.Event{
			Type:      "error",
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Data: map[string]any{
				"error": err.Error(),
			},
		})
	}
}

// ---------------------------------------------------------------------------
// Embedded & Dev Static Web UI Serving
// ---------------------------------------------------------------------------

func (s *Server) initStaticCache() {
	s.staticOnce.Do(func() {
		cache := make(map[string]*staticAsset, 32)
		_ = fs.WalkDir(web.EmbeddedFS, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil
			}
			data, readErr := fs.ReadFile(web.EmbeddedFS, p)
			if readErr != nil {
				return nil
			}
			asset := buildStaticAsset(p, data)
			cache[p] = asset
			return nil
		})
		s.staticCache = cache
	})
}

func buildStaticAsset(embedPath string, data []byte) *staticAsset {
	ct := contentTypeForPath(embedPath)
	cacheCtrl := "public, max-age=3600"
	if embedPath == "dist/index.html" || embedPath == "dist/app.css" || embedPath == "dist/app.js" || strings.HasPrefix(embedPath, "assets/locales/") || strings.HasPrefix(embedPath, "assets/st-shims/") {
		cacheCtrl = "no-cache"
	}

	compressible := shouldPrecompress(embedPath)
	asset := &staticAsset{
		raw:          data,
		etag:         computeStrongETag(data),
		contentType:  ct,
		cacheControl: cacheCtrl,
		compressible: compressible,
	}

	if compressible && len(data) > 0 {
		var brBuf bytes.Buffer
		bw := brotli.NewWriterLevel(&brBuf, 6)
		_, _ = bw.Write(data)
		_ = bw.Close()
		if brBuf.Len() > 0 && brBuf.Len() < len(data) {
			asset.br = brBuf.Bytes()
		}

		var gzBuf bytes.Buffer
		gw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
		if err == nil {
			_, _ = gw.Write(data)
			_ = gw.Close()
			if gzBuf.Len() > 0 && gzBuf.Len() < len(data) {
				asset.gz = gzBuf.Bytes()
			}
		}
	}

	return asset
}

func shouldPrecompress(embedPath string) bool {
	switch embedPath {
	case "dist/app.js", "dist/app.css", "dist/index.html", "assets/logo.svg", "assets/manifest.json":
		return true
	}
	ext := strings.ToLower(path.Ext(embedPath))
	switch ext {
	case ".js", ".css", ".html", ".svg", ".json":
		return true
	default:
		return false
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	urlPath := path.Clean("/" + r.URL.Path)

	// Never serve SPA fallback for unknown API routes.
	if strings.HasPrefix(urlPath, "/api/") || urlPath == "/api" {
		writeJSONError(w, http.StatusNotFound, "endpoint not found")
		return
	}

	embedRel, isFallback := mapURLToWebAsset(urlPath)
	if s.devWebDir != "" {
		s.serveDevStatic(w, r, embedRel, isFallback)
		return
	}

	s.initStaticCache()
	asset, ok := s.staticCache[embedRel]
	if !ok {
		if isFallback {
			writeJSONError(w, http.StatusNotFound, "web ui not found")
			return
		}
		http.NotFound(w, r)
		return
	}

	s.serveStaticAsset(w, r, asset)
}

func mapURLToWebAsset(urlPath string) (relPath string, isSPAFallback bool) {
	switch urlPath {
	case "/", "/index.html":
		return "dist/index.html", true
	case "/app.js":
		return "dist/app.js", false
	case "/app.css":
		return "dist/app.css", false
	case "/favicon.ico":
		return "assets/favicon.ico", false
	case "/manifest.json":
		return "assets/manifest.json", false
	}
	if strings.HasPrefix(urlPath, "/assets/") {
		return strings.TrimPrefix(urlPath, "/"), false
	}
	if strings.HasPrefix(urlPath, "/dist/") {
		return strings.TrimPrefix(urlPath, "/"), false
	}
	// SPA fallback for client-side routes without file extension.
	if path.Ext(urlPath) == "" {
		return "dist/index.html", true
	}
	return strings.TrimPrefix(urlPath, "/"), false
}

func (s *Server) serveStaticAsset(w http.ResponseWriter, r *http.Request, asset *staticAsset) {
	h := w.Header()
	h.Set("Content-Type", asset.contentType)
	h.Set("ETag", asset.etag)
	h.Set("Cache-Control", asset.cacheControl)
	if asset.compressible {
		appendVary(h, "Accept-Encoding")
	}

	if etagMatches(r.Header.Get("If-None-Match"), asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	body := asset.raw
	if asset.compressible {
		switch negotiateEncoding(r.Header.Get("Accept-Encoding")) {
		case "br":
			if len(asset.br) > 0 {
				h.Set("Content-Encoding", "br")
				body = asset.br
			}
		case "gzip":
			if len(asset.gz) > 0 {
				h.Set("Content-Encoding", "gzip")
				body = asset.gz
			}
		}
	}

	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (s *Server) serveDevStatic(w http.ResponseWriter, r *http.Request, relPath string, isFallback bool) {
	fullPath := filepath.Join(s.devWebDir, filepath.FromSlash(relPath))
	if !compat.IsPathUnderParent(s.devWebDir, fullPath) {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		// In dev mode, fall back to root index.html if dist/index.html has not been built yet.
		if isFallback && relPath == "dist/index.html" {
			altPath := filepath.Join(s.devWebDir, "index.html")
			if compat.IsPathUnderParent(s.devWebDir, altPath) {
				if altData, altErr := os.ReadFile(altPath); altErr == nil {
					data = altData
					err = nil
				}
			}
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}

	etag := computeStrongETag(data)
	w.Header().Set("Content-Type", contentTypeForPath(relPath))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func contentTypeForPath(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff2":
		return "font/woff2"
	default:
		if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

// ---------------------------------------------------------------------------
// JSON, ETag & Error helpers
// ---------------------------------------------------------------------------

func readLimitedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return io.ReadAll(r.Body)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	raw, err := readLimitedBody(w, r, limit)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid json: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	writeJSONError(w, http.StatusBadRequest, "invalid request body")
}

func writeError(w http.ResponseWriter, err error) {
	if err == nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if errors.Is(err, compat.ErrIntegrityMismatch) {
		writeJSONError(w, http.StatusConflict, "integrity mismatch")
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "not found"), strings.Contains(lower, "does not exist"):
		writeJSONError(w, http.StatusNotFound, sanitizeErrMsg(msg))
	case strings.Contains(lower, "invalid"),
		strings.Contains(lower, "required"),
		strings.Contains(lower, "empty"),
		strings.Contains(lower, "escapes"),
		strings.Contains(lower, "unsupported"),
		strings.Contains(lower, "corrupt"),
		strings.Contains(lower, "malformed"),
		strings.Contains(lower, "not a png"),
		strings.Contains(lower, "missing"):
		writeJSONError(w, http.StatusBadRequest, sanitizeErrMsg(msg))
	default:
		writeJSONError(w, http.StatusInternalServerError, sanitizeErrMsg(msg))
	}
}

func sanitizeErrMsg(msg string) string {
	// Keep error messages concise and free of multi-line stack traces.
	if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
		msg = msg[:idx]
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "request failed"
	}
	return msg
}

func computeStrongETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		t := strings.TrimSpace(part)
		if t == "*" || t == etag || strings.TrimPrefix(t, "W/") == etag {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
