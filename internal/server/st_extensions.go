package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"voidwaifu/internal/agent"
	"voidwaifu/internal/compat"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/stplugins"
)

func (s *Server) registerSillyTavernCompatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/backends/chat-completions/generate", s.handleSTChatCompletionsGenerate)
	mux.HandleFunc("POST /api/v1/chat/completions", s.handleSTChatCompletionsGenerate)
	// SillyTavern Extension Manager API (ST-compatible paths + VoidWaifu /api/v1 aliases)
	mux.HandleFunc("GET /api/extensions/discover", s.handleSTDiscoverExtensions)
	mux.HandleFunc("POST /api/extensions/install", s.handleSTInstallExtension)
	mux.HandleFunc("POST /api/extensions/update", s.handleSTUpdateExtension)
	mux.HandleFunc("POST /api/extensions/version", s.handleSTExtensionVersion)
	mux.HandleFunc("POST /api/extensions/branches", s.handleSTExtensionBranches)
	mux.HandleFunc("POST /api/extensions/branch", s.handleSTExtensionSwitchBranch)
	mux.HandleFunc("POST /api/extensions/switch", s.handleSTExtensionSwitchBranch)
	mux.HandleFunc("POST /api/extensions/move", s.handleSTMoveExtension)
	mux.HandleFunc("POST /api/extensions/delete", s.handleSTDeleteExtension)

	mux.HandleFunc("GET /api/v1/extensions", s.handleListExtensionsDetailed)
	mux.HandleFunc("POST /api/v1/extensions/install", s.handleSTInstallExtension)
	mux.HandleFunc("POST /api/v1/extensions/update", s.handleSTUpdateExtension)
	mux.HandleFunc("POST /api/v1/extensions/version", s.handleSTExtensionVersion)
	mux.HandleFunc("POST /api/v1/extensions/branches", s.handleSTExtensionBranches)
	mux.HandleFunc("POST /api/v1/extensions/branch", s.handleSTExtensionSwitchBranch)
	mux.HandleFunc("POST /api/v1/extensions/switch", s.handleSTExtensionSwitchBranch)
	mux.HandleFunc("POST /api/v1/extensions/move", s.handleSTMoveExtension)
	mux.HandleFunc("POST /api/v1/extensions/delete", s.handleSTDeleteExtension)

	// SillyTavern Server Plugin sidecar management & reverse proxy (/api/plugins/<id>/*)
	mux.HandleFunc("GET /api/v1/server-plugins/status", s.handleServerPluginsStatus)
	mux.HandleFunc("POST /api/v1/server-plugins/toggle", s.handleServerPluginsToggle)
	mux.HandleFunc("POST /api/v1/server-plugins/reload", s.handleServerPluginsReload)
	pluginProxy := s.handleServerPluginProxy()
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		mux.Handle(method+" /api/plugins/", pluginProxy)
	}

	// SillyTavern browser extension ES Module shims & third-party extension asset serving
	mux.HandleFunc("GET /script.js", s.handleSTShimFile("assets/st-shims/script.js"))
	mux.HandleFunc("HEAD /script.js", s.handleSTShimFile("assets/st-shims/script.js"))
	mux.HandleFunc("GET /lib.js", s.handleSTShimFile("assets/st-shims/lib.js"))
	mux.HandleFunc("HEAD /lib.js", s.handleSTShimFile("assets/st-shims/lib.js"))
	mux.HandleFunc("GET /scripts/", s.handleSTScripts)
	mux.HandleFunc("HEAD /scripts/", s.handleSTScripts)

	// Lightweight SillyTavern legacy API shims commonly called directly by third-party extensions
	mux.HandleFunc("GET /csrf-token", s.handleSTCSRFToken)
	mux.HandleFunc("POST /api/backends/chat-completions/status", s.handleSTCompletionStatus)
	mux.HandleFunc("POST /api/avatars/get", s.handleSTAvatars)
	mux.HandleFunc("GET /User%20Avatars/{file}", s.handleSTAvatar)
	mux.HandleFunc("POST /api/settings/get", s.handleSTSettingsGet)
	mux.HandleFunc("POST /api/settings/save", s.handleSTSettingsSave)
	mux.HandleFunc("POST /api/characters/all", s.handleSTCharactersAll)
	mux.HandleFunc("POST /api/characters/merge-attributes", s.handleSTCharactersMergeAttributes)
	mux.HandleFunc("POST /api/worldinfo/get", s.handleSTWorldInfoGet)
	mux.HandleFunc("POST /api/worldinfo/edit", s.handleSTWorldInfoEdit)
	mux.HandleFunc("POST /api/chats/get", s.handleSTChatsGet)
	mux.HandleFunc("POST /api/v1/chats/metadata", s.handleChatMetadata)
	mux.HandleFunc("POST /api/chats/save", s.handleSTChatsSave)
}

func (s *Server) extensionsEnabled() bool {
	return s.cfg == nil || s.cfg.ExtensionsEnabled
}

func (s *Server) publishExtensionsChanged() {
	if s.eventBus != nil {
		s.eventBus.Publish(agent.LiveEvent{
			Type:      "resource.changed",
			Resources: []string{"extensions"},
		})
	}
}

func writeSTExtensionError(w http.ResponseWriter, err error) {
	if err == nil {
		writeJSONError(w, http.StatusInternalServerError, "extension operation failed")
		return
	}
	switch {
	case errors.Is(err, stplugins.ErrAlreadyExists):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, stplugins.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, stplugins.ErrForbiddenPath):
		writeJSONError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, stplugins.ErrInvalidName),
		errors.Is(err, stplugins.ErrInvalidURL),
		errors.Is(err, stplugins.ErrInvalidManifest):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, sanitizeErrMsg(err.Error()))
	}
}

func (s *Server) handleSTDiscoverExtensions(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSON(w, http.StatusOK, []stplugins.DiscoveredExtension{})
		return
	}
	items, err := s.extMgr.Discover()
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	if items == nil {
		items = []stplugins.DiscoveredExtension{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleListExtensionsDetailed(w http.ResponseWriter, r *http.Request) {
	items := []stplugins.ExtensionInfo{}
	if s.extensionsEnabled() && s.extMgr != nil {
		listed, err := s.extMgr.ListDetailed()
		if err != nil {
			writeSTExtensionError(w, err)
			return
		}
		if listed != nil {
			items = listed
		}
	}

	var spStatus stplugins.ServerPluginsStatus
	var discovered []string
	if s.serverPlugins != nil {
		spStatus = s.serverPlugins.Status()
		discovered, _ = s.serverPlugins.Discover()
	}
	if discovered == nil {
		discovered = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":    s.extensionsEnabled(),
		"extensions": items,
		"server_plugins": map[string]any{
			"status":     spStatus,
			"discovered": discovered,
		},
	})
}

func (s *Server) handleSTInstallExtension(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() {
		writeJSONError(w, http.StatusForbidden, "extensions are disabled in config")
		return
	}
	if s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		URL    string `json:"url"`
		Branch string `json:"branch"`
		Global bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.extMgr.Install(r.Context(), strings.TrimSpace(req.URL), strings.TrimSpace(req.Branch), req.Global)
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSTUpdateExtension(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() {
		writeJSONError(w, http.StatusForbidden, "extensions are disabled in config")
		return
	}
	if s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Global        bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	res, err := s.extMgr.Update(r.Context(), name, req.Global)
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSTExtensionVersion(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Global        bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	res, err := s.extMgr.Version(r.Context(), name, req.Global)
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSTExtensionBranches(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Global        bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	branches, err := s.extMgr.Branches(r.Context(), name, req.Global)
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	if branches == nil {
		branches = []stplugins.BranchInfo{}
	}
	writeJSON(w, http.StatusOK, branches)
}

func (s *Server) handleSTExtensionSwitchBranch(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Branch        string `json:"branch"`
		Global        bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	if err := s.extMgr.SwitchBranch(r.Context(), name, strings.TrimSpace(req.Branch), req.Global); err != nil {
		writeSTExtensionError(w, err)
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSTMoveExtension(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Source        string `json:"source"`
		Destination   string `json:"destination"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	if err := s.extMgr.Move(name, strings.TrimSpace(req.Source), strings.TrimSpace(req.Destination)); err != nil {
		writeSTExtensionError(w, err)
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSTDeleteExtension(w http.ResponseWriter, r *http.Request) {
	if !s.extensionsEnabled() || s.extMgr == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "extension manager unavailable")
		return
	}
	var req struct {
		ExtensionName string `json:"extensionName"`
		Name          string `json:"name"`
		Global        bool   `json:"global"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	name := firstNonEmpty(req.ExtensionName, req.Name)
	removedPath, err := s.extMgr.Delete(name, req.Global)
	if err != nil {
		writeSTExtensionError(w, err)
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": removedPath})
}

// --- Server Plugins (Node.js sidecar) ---

func (s *Server) handleServerPluginsStatus(w http.ResponseWriter, r *http.Request) {
	if s.serverPlugins == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     stplugins.ServerPluginsStatus{Plugins: []stplugins.LoadedServerPlugin{}, Errors: []string{}, RecentLogs: []string{}, Dirs: []string{}},
			"discovered": []string{},
		})
		return
	}
	discovered, _ := s.serverPlugins.Discover()
	if discovered == nil {
		discovered = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     s.serverPlugins.Status(),
		"discovered": discovered,
	})
}

func (s *Server) handleServerPluginsToggle(w http.ResponseWriter, r *http.Request) {
	if s.serverPlugins == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "server plugin manager unavailable")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	err := s.serverPlugins.SetEnabled(r.Context(), req.Enabled)
	discovered, _ := s.serverPlugins.Discover()
	if discovered == nil {
		discovered = []string{}
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":      sanitizeErrMsg(err.Error()),
			"status":     s.serverPlugins.Status(),
			"discovered": discovered,
		})
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"status":     s.serverPlugins.Status(),
		"discovered": discovered,
	})
}

func (s *Server) handleServerPluginsReload(w http.ResponseWriter, r *http.Request) {
	if s.serverPlugins == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "server plugin manager unavailable")
		return
	}
	err := s.serverPlugins.Reload(r.Context())
	discovered, _ := s.serverPlugins.Discover()
	if discovered == nil {
		discovered = []string{}
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":      sanitizeErrMsg(err.Error()),
			"status":     s.serverPlugins.Status(),
			"discovered": discovered,
		})
		return
	}
	s.publishExtensionsChanged()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"status":     s.serverPlugins.Status(),
		"discovered": discovered,
	})
}

func (s *Server) handleServerPluginProxy() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.serverPlugins == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "server plugins unavailable")
			return
		}
		s.serverPlugins.ProxyHandler().ServeHTTP(w, r)
	})
}

// --- ES Module Shims & Third-Party Extension Asset Serving ---

func (s *Server) handleSTShimFile(embedRel string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.serveEmbeddedOrDevAsset(w, r, embedRel) {
			http.NotFound(w, r)
		}
	}
}

func (s *Server) handleSTScripts(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Path
	if strings.Contains(rawPath, "..") || strings.ContainsRune(rawPath, '\\') || strings.ContainsRune(rawPath, 0) {
		writeJSONError(w, http.StatusForbidden, "forbidden path")
		return
	}
	cleanURL := path.Clean("/" + rawPath)

	// 1. Third-party extension files: /scripts/extensions/third-party/<folder>/<subpath...>
	if rest, ok := strings.CutPrefix(cleanURL, "/scripts/extensions/third-party/"); ok {
		s.serveExtensionAsset(w, r, rest)
		return
	}

	// 2. Embedded SillyTavern ES Module shims: /scripts/<subpath> -> assets/st-shims/scripts/<subpath>
	rel := strings.TrimPrefix(cleanURL, "/")
	shimRel := "assets/st-shims/" + rel
	if s.serveEmbeddedOrDevAsset(w, r, shimRel) {
		return
	}

	// 3. Fallback for extensions omitting "third-party/" in template/asset fetches:
	//    /scripts/extensions/<folder>/<subpath...>
	if rest, ok := strings.CutPrefix(cleanURL, "/scripts/extensions/"); ok {
		if strings.Contains(rest, "/") {
			s.serveExtensionAsset(w, r, rest)
			return
		}
	}

	http.NotFound(w, r)
}

func (s *Server) serveEmbeddedOrDevAsset(w http.ResponseWriter, r *http.Request, relPath string) bool {
	if s.devWebDir != "" {
		fullPath := filepath.Join(s.devWebDir, filepath.FromSlash(relPath))
		if !compat.IsPathUnderParent(s.devWebDir, fullPath) {
			return false
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return false
		}
		etag := computeStrongETag(data)
		w.Header().Set("Content-Type", contentTypeForPath(relPath))
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-store")
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return true
	}

	s.initStaticCache()
	asset, ok := s.staticCache[relPath]
	if !ok {
		return false
	}
	s.serveStaticAsset(w, r, asset)
	return true
}

func (s *Server) serveExtensionAsset(w http.ResponseWriter, r *http.Request, folderAndSub string) {
	if !s.extensionsEnabled() {
		writeJSONError(w, http.StatusForbidden, "extensions are disabled")
		return
	}
	if s.extMgr == nil {
		http.NotFound(w, r)
		return
	}
	folder, subPath, ok := strings.Cut(folderAndSub, "/")
	if !ok || folder == "" || subPath == "" {
		http.NotFound(w, r)
		return
	}
	absPath, err := s.extMgr.ResolveAssetPath(folder, subPath)
	if err != nil {
		if errors.Is(err, stplugins.ErrForbiddenPath) || errors.Is(err, stplugins.ErrInvalidName) {
			writeJSONError(w, http.StatusForbidden, "forbidden extension asset path")
			return
		}
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	etag := computeStrongETag(data)
	w.Header().Set("Content-Type", contentTypeForPath(absPath))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// --- Lightweight SillyTavern Legacy API Shims ---

func (s *Server) handleSTCSRFToken(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"token": "voidwaifu-compat"})
}

func (s *Server) handleSTSettingsGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Presets == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	settings, err := s.store.Presets.GetSettings()
	if err != nil {
		writeError(w, err)
		return
	}
	rawJSON, _ := json.Marshal(settings)
	worlds, _ := s.store.Worlds.List()
	if worlds == nil {
		worlds = []string{}
	}
	presets, _ := s.store.Presets.ListOpenAI()
	if presets == nil {
		presets = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":       string(rawJSON),
		"world_names":    worlds,
		"openai_presets": presets,
	})
}

func (s *Server) handleSTSettingsSave(w http.ResponseWriter, r *http.Request) {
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
	if _, err := s.store.Presets.SaveSTSettings(patch); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func (s *Server) handleSTCharactersAll(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, cards)
}

func (s *Server) handleSTCharactersMergeAttributes(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Characters == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req map[string]any
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	avatar, _ := req["avatar"].(string)
	avatar = strings.TrimSpace(avatar)
	if avatar == "" {
		writeJSONError(w, http.StatusBadRequest, "avatar is required")
		return
	}
	card, err := s.store.Characters.Get(avatar)
	if err != nil {
		writeError(w, err)
		return
	}
	if dataMap, ok := req["data"].(map[string]any); ok {
		if extMap, ok := dataMap["extensions"].(map[string]any); ok {
			if card.Extensions == nil {
				card.Extensions = map[string]any{}
			}
			for k, v := range extMap {
				card.Extensions[k] = v
			}
		}
	}
	if extMap, ok := req["extensions"].(map[string]any); ok {
		if card.Extensions == nil {
			card.Extensions = map[string]any{}
		}
		for k, v := range extMap {
			card.Extensions[k] = v
		}
	}
	saved, err := s.store.Characters.Save(card, nil)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleSTWorldInfoGet(w http.ResponseWriter, r *http.Request) {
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
	book, err := s.store.Worlds.Get(strings.TrimSpace(req.Name))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, book)
}

func (s *Server) handleSTWorldInfoEdit(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Worlds == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Name string                `json:"name"`
		Data *compat.WorldInfoBook `json:"data"`
	}
	if err := decodeJSONBody(w, r, maxUploadBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Name) == "" || req.Data == nil {
		writeJSONError(w, http.StatusBadRequest, "name and data are required")
		return
	}
	if err := s.store.Worlds.Save(strings.TrimSpace(req.Name), req.Data); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSTChatsGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		ChName    string `json:"ch_name"`
		AvatarURL string `json:"avatar_url"`
		FileName  string `json:"file_name"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	charName := firstNonEmpty(req.AvatarURL, req.ChName)
	fileName := strings.TrimSpace(req.FileName)
	if charName == "" || fileName == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file_name are required")
		return
	}
	if !strings.HasSuffix(strings.ToLower(fileName), ".jsonl") {
		fileName += ".jsonl"
	}
	loaded, err := s.store.Chats.GetChat(charName, fileName)
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]any, 0, len(loaded.Messages)+1)
	out = append(out, loaded.Header)
	for _, m := range loaded.Messages {
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSTChatsSave(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		ChName    string            `json:"ch_name"`
		AvatarURL string            `json:"avatar_url"`
		FileName  string            `json:"file_name"`
		Chat      []json.RawMessage `json:"chat"`
	}
	if err := decodeJSONBody(w, r, maxChatBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	charName := firstNonEmpty(req.AvatarURL, req.ChName)
	fileName := strings.TrimSpace(req.FileName)
	if charName == "" || fileName == "" {
		writeJSONError(w, http.StatusBadRequest, "character and file_name are required")
		return
	}
	if !strings.HasSuffix(strings.ToLower(fileName), ".jsonl") {
		fileName += ".jsonl"
	}
	var header compat.ChatHeader
	if len(req.Chat) == 0 || !validChatEntry(req.Chat[0], &header) {
		writeJSONError(w, 400, "invalid or missing chat header")
		return
	}
	msgs := make([]compat.ChatMessage, len(req.Chat)-1)
	for i, raw := range req.Chat[1:] {
		if !validChatEntry(raw, &msgs[i]) {
			writeJSONError(w, 400, fmt.Sprintf("invalid chat message at entry %d", i+1))
			return
		}
	}
	if _, _, err := s.store.Chats.SaveChat(charName, fileName, header, msgs); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "ok"})
}

func validChatEntry(raw json.RawMessage, target any) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	date := "send_date"
	if _, header := target.(*compat.ChatHeader); header {
		date = "create_date"
		if fields["mes"] != nil || (fields["user_name"] == nil && fields["character_name"] == nil && fields["chat_metadata"] == nil && fields[date] == nil) {
			return false
		}
	} else {
		if mes := fields["mes"]; len(mes) == 0 || mes[0] != '"' {
			return false
		}
		if id := fields["swipe_id"]; len(id) > 0 && id[0] == '"' {
			var str string
			if json.Unmarshal(id, &str) != nil {
				return false
			}
			n, err := strconv.Atoi(str)
			if err != nil || n < 0 {
				return false
			}
			fields["swipe_id"] = json.RawMessage(strconv.Itoa(n))
			raw, err = json.Marshal(fields)
			if err != nil {
				return false
			}
		}
	}
	for _, key := range []string{"user_name", "character_name", "chat_metadata", "name", "is_user", "is_system", "extra", "swipe_id", "swipes", "swipe_info", "title", "force_avatar", "gen_started", "gen_finished", date} {
		if string(fields[key]) == "null" {
			return false
		}
	}
	// Legacy date decoders also accept arbitrary JSON. Limit writes to strings and numbers.
	if d := fields[date]; len(d) > 0 && d[0] != '"' && d[0] != '-' && (d[0] < '0' || d[0] > '9') {
		return false
	}
	if json.Unmarshal(raw, target) != nil {
		return false
	}
	msg, ok := target.(*compat.ChatMessage)
	return !ok || msg.SwipeID >= 0
}

func (s *Server) handleChatMetadata(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.Chats == nil {
		writeJSONError(w, 503, "store unavailable")
		return
	}
	var req struct {
		Character string                     `json:"character"`
		File      string                     `json:"file_name"`
		Metadata  map[string]json.RawMessage `json:"chat_metadata"`
	}
	if err := decodeJSONBody(w, r, maxChatBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.Metadata == nil || strings.TrimSpace(req.Character) == "" || strings.TrimSpace(req.File) == "" || strings.ContainsAny(req.Character+req.File, "/\\") {
		writeJSONError(w, 400, "valid character, file_name and chat_metadata required")
		return
	}
	size, hash, err := s.store.Chats.UpdateMetadata(req.Character, req.File, req.Metadata)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"file_size": size, "tail_hash": hash})
}

func isAvatarImage(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpeg", ".jpg", ".gif", ".webp", ".avif":
		return true
	}
	return false
}

func (s *Server) handleSTAvatars(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	files, err := os.ReadDir(s.store.Dirs.UserAvatars)
	if err != nil {
		writeError(w, err)
		return
	}
	names := []string{}
	for _, file := range files {
		if file.Type().IsRegular() && isAvatarImage(file.Name()) {
			names = append(names, file.Name())
		}
	}
	writeJSON(w, http.StatusOK, names)
}

func (s *Server) handleSTAvatar(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if s.store == nil || filepath.Base(name) != name || !isAvatarImage(name) {
		http.NotFound(w, r)
		return
	}
	file := filepath.Join(s.store.Dirs.UserAvatars, name)
	if st, err := os.Lstat(file); err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, file)
}

// Report the local CLI model catalog in the OpenAI list format expected by ST.
// Remote proxy credentials in the request are irrelevant to CLI discovery.
func (s *Server) handleSTCompletionStatus(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source string `json:"chat_completion_source"`
	}
	if err := decodeJSONBody(w, r, maxJSONBodyBytes, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	models, err := s.llmClient.ListModels(r.Context(), req.Source, "", "")
	if err != nil || models == nil {
		models = []llm.ModelInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": models})
}
