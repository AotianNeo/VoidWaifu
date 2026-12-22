package stplugins

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed host/plugin-host.mjs
var hostScript string

type LoadedServerPlugin struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}
type ServerPluginsStatus struct {
	Enabled       bool                 `json:"enabled"`
	Running       bool                 `json:"running"`
	NodeAvailable bool                 `json:"node_available"`
	Dirs          []string             `json:"dirs"`
	Plugins       []LoadedServerPlugin `json:"plugins"`
	Errors        []string             `json:"errors"`
	RecentLogs    []string             `json:"recent_logs"`
}

type readiness struct {
	Ready   bool
	Port    int
	Plugins []LoadedServerPlugin
	Errors  []string
}
type sidecar struct {
	cmd      *exec.Cmd
	done     chan struct{}
	ready    chan readiness
	token    string
	target   *url.URL
	stopping bool
}

type ServerPluginManager struct {
	lifecycle sync.Mutex
	mu        sync.RWMutex
	status    ServerPluginsStatus
	host      *sidecar
}

func NewServerPluginManager(dirs []string, enabled bool) *ServerPluginManager {
	return &ServerPluginManager{status: ServerPluginsStatus{Enabled: enabled, Dirs: slices.DeleteFunc(slices.Clone(dirs), func(dir string) bool { return dir == "" }), Plugins: []LoadedServerPlugin{}, Errors: []string{}, RecentLogs: []string{}}}
}
func (m *ServerPluginManager) Status() ServerPluginsStatus {
	m.mu.RLock()
	s := m.status
	s.Dirs = slices.Clone(s.Dirs)
	s.Plugins = slices.Clone(s.Plugins)
	s.Errors = slices.Clone(s.Errors)
	s.RecentLogs = slices.Clone(s.RecentLogs)
	m.mu.RUnlock()
	_, err := exec.LookPath("node")
	s.NodeAvailable = err == nil
	return s
}

// Discover returns candidate files and package directories without starting Node.
func (m *ServerPluginManager) Discover() ([]string, error) {
	out := []string{}
	for _, dir := range m.status.Dirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				for _, file := range []string{"index.js", "index.cjs", "index.mjs", "package.json"} {
					entryPath := filepath.Join(path, file)
					if st, err := os.Lstat(entryPath); err != nil || !st.Mode().IsRegular() {
						continue
					}
					if file == "package.json" {
						var pkg struct{ Main string }
						data, err := os.ReadFile(entryPath)
						if err != nil || json.Unmarshal(data, &pkg) != nil || !filepath.IsLocal(pkg.Main) {
							continue
						}
						if st, err := os.Lstat(filepath.Join(path, pkg.Main)); err != nil || !st.Mode().IsRegular() {
							continue
						}
					}
					out = append(out, path)
					break
				}
			} else if entry.Type().IsRegular() {
				switch filepath.Ext(path) {
				case ".js", ".mjs", ".cjs":
					out = append(out, path)
				}
			}
		}
	}
	return out, nil
}

// exec.Cmd serializes writes when stdout and stderr share the same writer.
type hostOutput struct {
	manager *ServerPluginManager
	ready   chan readiness
	partial string
}

func (w *hostOutput) Write(data []byte) (int, error) {
	w.partial += string(data)
	for {
		line, rest, ok := strings.Cut(w.partial, "\n")
		if !ok {
			if len(w.partial) > 4<<20 {
				w.partial = ""
			}
			break
		}
		w.partial = rest
		var r readiness
		if w.ready != nil && json.Unmarshal([]byte(line), &r) == nil && r.Ready && r.Port > 0 && r.Port <= 65535 {
			w.ready <- r
			w.ready = nil
			continue
		}
		m := w.manager
		m.mu.Lock()
		logs := append(m.status.RecentLogs, strings.Clone(line[:min(len(line), 4096)]))
		m.status.RecentLogs = logs[max(0, len(logs)-100):]
		m.mu.Unlock()
	}
	return len(data), nil
}

func (m *ServerPluginManager) Start(ctx context.Context) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.start(ctx)
}
func (m *ServerPluginManager) start(ctx context.Context) (err error) {
	m.mu.Lock()
	if !m.status.Enabled || m.host != nil {
		m.mu.Unlock()
		return nil
	}
	m.status.Errors = []string{}
	m.mu.Unlock()
	defer func() {
		if err != nil && !errors.Is(err, context.Canceled) {
			m.mu.Lock()
			m.status.Errors = append(m.status.Errors, err.Error())
			m.mu.Unlock()
		}
	}()
	candidates, err := m.Discover()
	if err != nil || len(candidates) == 0 {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	dirs, _ := json.Marshal(m.status.Dirs)
	cmd := exec.Command("node", "--input-type=module", "-e", hostScript)
	h := &sidecar{cmd: cmd, done: make(chan struct{}), ready: make(chan readiness, 1), token: rand.Text()}
	cmd.Env = append(os.Environ(), "VW_PLUGINS_DIRS="+string(dirs), "VW_PORT=0", "VW_HOST_TOKEN="+h.token)
	output := &hostOutput{manager: m, ready: h.ready}
	cmd.Stdout = output
	cmd.Stderr = output
	cmd.WaitDelay = 30 * time.Millisecond
	if err = cmd.Start(); err != nil {
		return err
	}
	m.mu.Lock()
	m.host = h
	m.mu.Unlock()
	go func() {
		waitErr := cmd.Wait()
		m.mu.Lock()
		if m.host == h {
			if !h.stopping && m.status.Running {
				m.status.Errors = append(m.status.Errors, fmt.Sprintf("plugin host exited unexpectedly (%v)", waitErr))
			}
			m.host = nil
			m.status.Running = false
			m.status.Plugins = []LoadedServerPlugin{}
		}
		close(h.done)
		m.mu.Unlock()
	}()
	// Allow Stop to interrupt a plugin that never finishes init.
	m.lifecycle.Unlock()
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var r readiness
	select {
	case r = <-h.ready:
	case <-h.done:
	case <-startup.Done():
	}
	m.lifecycle.Lock()
	if h.stopping {
		return context.Canceled
	}
	if r.Ready {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.host != h {
			return errors.New("plugin host exited during startup")
		}
		h.target = &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", r.Port)}
		m.status.Running = true
		m.status.Plugins = r.Plugins
		m.status.Errors = r.Errors
		return nil
	}
	if startup.Err() != nil {
		m.mu.RLock()
		current := m.host == h
		m.mu.RUnlock()
		if current {
			_ = m.stop(context.Background())
		}
		return startup.Err()
	}
	return errors.New("plugin host exited before readiness")
}
func (m *ServerPluginManager) Stop(ctx context.Context) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.stop(ctx)
}
func (m *ServerPluginManager) stop(ctx context.Context) error {
	m.mu.Lock()
	h := m.host
	if h == nil {
		m.mu.Unlock()
		return nil
	}
	h.stopping = true
	m.status.Running = false
	m.mu.Unlock()
	_ = h.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-h.done:
		return nil
	case <-ctx.Done():
	case <-time.After(100 * time.Millisecond):
	}
	if err := h.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	select {
	case <-h.done:
		return nil
	case <-time.After(40 * time.Millisecond):
		return errors.New("plugin host shutdown timed out")
	}
}
func (m *ServerPluginManager) Reload(ctx context.Context) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if err := m.stop(ctx); err != nil {
		return err
	}
	return m.start(ctx)
}
func (m *ServerPluginManager) SetEnabled(ctx context.Context, enabled bool) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	m.status.Enabled = enabled
	m.mu.Unlock()
	if enabled {
		return m.start(ctx)
	}
	return m.stop(ctx)
}

func (m *ServerPluginManager) ProxyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(code int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(code)})
		}
		path, ok := strings.CutPrefix(r.URL.Path, "/api/plugins/")
		id, _, _ := strings.Cut(path, "/")
		m.mu.RLock()
		h := m.host
		running := m.status.Enabled && m.status.Running && h != nil
		known := slices.ContainsFunc(m.status.Plugins, func(p LoadedServerPlugin) bool { return p.ID == id })
		m.mu.RUnlock()
		if !running {
			fail(503)
			return
		}
		if !ok || !known {
			fail(404)
			return
		}
		proxy := httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(h.target)
				p.Out.Header.Set("X-VoidWaifu-Plugin-Token", h.token)
			},
			ErrorHandler: func(http.ResponseWriter, *http.Request, error) { fail(503) },
		}
		proxy.ServeHTTP(w, r)
	})
}
