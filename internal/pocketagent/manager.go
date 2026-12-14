package pocketagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"voidwaifu/internal/compat"
)

const (
	defaultAPIPort        = 18790
	defaultUpstreamCommit = "b9c4b8e"
	defaultTailLines      = 100
	maxTailLines          = 5000
)

// Status describes the live availability, upgrade mode, configuration paths, and runtime state
// of the vendored PocketAgent gateway.
type Status struct {
	Available          bool     `json:"available"`
	Built              bool     `json:"built"`
	Running            bool     `json:"running"`
	PID                int      `json:"pid,omitempty"`
	ManagedByVoidWaifu bool     `json:"managed_by_voidwaifu"`
	InPlaceUpgraded    bool     `json:"in_place_upgraded"`
	VendorDir          string   `json:"vendor_dir"`
	DataDir            string   `json:"data_dir"`
	ConfigPath         string   `json:"config_path"`
	DashboardURL       string   `json:"dashboard_url"`
	APIPort            int      `json:"api_port"`
	UpstreamCommit     string   `json:"upstream_commit"`
	Engines            []string `json:"engines"`
}

// Manager supervises the vendored PocketAgent runtime and provides 100% backward-compatible
// in-place upgrade integration with existing ~/.pocketagent installations.
type Manager struct {
	voidwaifuDataRoot string
	voidwaifuBinary   string
	repoRoot          string
	vendorDir         string

	mu         sync.Mutex
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	managedPID int
	done       chan struct{}
}

type lockFilePayload struct {
	PID       int   `json:"pid"`
	StartedAt int64 `json:"startedAt"`
}

type upstreamMetadata struct {
	Commit string `json:"commit"`
}

type parsedConfigSubset struct {
	Gateway struct {
		Port    int    `yaml:"port"`
		DataDir string `yaml:"dataDir"`
	} `yaml:"gateway"`
}

// NewManager creates a PocketAgent supervisor bound to the given VoidWaifu data root and binary path.
func NewManager(voidwaifuDataRoot string, voidwaifuBinary string) *Manager {
	cleanDataRoot := strings.TrimSpace(voidwaifuDataRoot)
	if cleanDataRoot != "" {
		if abs, err := filepath.Abs(expandHome(cleanDataRoot)); err == nil {
			cleanDataRoot = abs
		}
	}
	cleanBinary := strings.TrimSpace(voidwaifuBinary)
	if cleanBinary != "" && (strings.ContainsRune(cleanBinary, filepath.Separator) || strings.ContainsRune(cleanBinary, '/')) {
		if abs, err := filepath.Abs(expandHome(cleanBinary)); err == nil {
			cleanBinary = abs
		}
	}

	repoRoot, vendorDir := resolveRepoAndVendorDir(cleanBinary)
	return &Manager{
		voidwaifuDataRoot: cleanDataRoot,
		voidwaifuBinary:   cleanBinary,
		repoRoot:          repoRoot,
		vendorDir:         vendorDir,
	}
}

// DataDir resolves the PocketAgent home/data directory.
// It auto-detects an existing ~/.pocketagent directory (or POCKETAGENT_HOME) for seamless
// in-place upgrade compatibility; otherwise it falls back to <voidwaifuDataRoot>/pocketagent.
func (m *Manager) DataDir() string {
	dir, _ := m.resolveHomeDir()
	return dir
}

// ConfigPath returns the path to PocketAgent's config.yaml file.
func (m *Manager) ConfigPath() string {
	return filepath.Join(m.DataDir(), "config.yaml")
}

// Status returns a live snapshot of the vendored PocketAgent installation and gateway process.
func (m *Manager) Status() Status {
	homeDir, inPlace := m.resolveHomeDir()
	cfgPath := filepath.Join(homeDir, "config.yaml")
	apiPort, effectiveDataDir := m.readConfigHints(cfgPath, homeDir)

	_, distErr := m.resolveValidatedDistEntry()
	built := distErr == nil
	_, nodeErr := exec.LookPath("node")
	pkgExists := fileExists(filepath.Join(m.vendorDir, "package.json"))
	available := pkgExists && nodeErr == nil

	running, pid, managed := m.inspectRunningState(effectiveDataDir, homeDir)

	return Status{
		Available:          available,
		Built:              built,
		Running:            running,
		PID:                pid,
		ManagedByVoidWaifu: managed,
		InPlaceUpgraded:    inPlace,
		VendorDir:          m.vendorDir,
		DataDir:            effectiveDataDir,
		ConfigPath:         cfgPath,
		DashboardURL:       fmt.Sprintf("http://127.0.0.1:%d", apiPort),
		APIPort:            apiPort,
		UpstreamCommit:     m.readUpstreamCommit(),
		Engines:            []string{"claude", "codex", "agy", "grok", "voidwaifu"},
	}
}

// GetConfigYAML reads PocketAgent's config.yaml if present.
// Returns ("", false, nil) when the config file does not exist yet.
func (m *Manager) GetConfigYAML() (string, bool, error) {
	cfgPath := m.ConfigPath()
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read pocketagent config: %w", err)
	}
	return string(data), true, nil
}

// SaveConfigYAML validates YAML syntax and atomically persists PocketAgent's config.yaml.
func (m *Manager) SaveConfigYAML(content string) error {
	if strings.TrimSpace(content) == "" {
		return errors.New("pocketagent config YAML cannot be empty")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return fmt.Errorf("invalid pocketagent config YAML: %w", err)
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("pocketagent config YAML must be a top-level mapping")
	}

	cfgPath := m.ConfigPath()
	if err := compat.WriteFileAtomic(cfgPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("save pocketagent config: %w", err)
	}
	return nil
}

// InitDefaultConfig writes a starter config.yaml wired to VoidWaifu ONLY if config.yaml
// is not already present (unless force is true). It never overwrites an existing
// ~/.pocketagent/config.yaml when force is false.
func (m *Manager) InitDefaultConfig(force bool) (string, error) {
	homeDir, _ := m.resolveHomeDir()
	cfgPath := filepath.Join(homeDir, "config.yaml")

	if !force && fileExists(cfgPath) {
		return cfgPath, nil
	}

	vwBinary := m.resolvedVoidWaifuBinary()
	vwDataRoot := m.voidwaifuDataRoot
	if vwDataRoot == "" {
		vwDataRoot = "./data"
	}

	starter := fmt.Sprintf(`# PocketAgent Configuration (managed by VoidWaifu)
# 100%% compatible with Claude Code, Codex, Antigravity (agy), Grok, and VoidWaifu.

defaultEngine: "voidwaifu"

gateway:
  port: %d
  dataDir: %q
  logLevel: "info"
  logFormat: "pretty"

engines:
  default: "voidwaifu"
  voidwaifu:
    binary: %q
    dataRoot: %q
    worlds: []
    extraArgs: []

bots: []
  # Uncomment and add your Telegram or Discord bot token:
  # - name: "voidwaifu-bot"
  #   channel: telegram
  #   token: "${TELEGRAM_BOT_TOKEN}"
  #   engine: "voidwaifu"
`, defaultAPIPort, homeDir, vwBinary, vwDataRoot)

	if err := compat.WriteFileAtomic(cfgPath, []byte(starter), 0o600); err != nil {
		return "", fmt.Errorf("write default pocketagent config: %w", err)
	}
	return cfgPath, nil
}

// Start launches the vendored PocketAgent gateway in supervised foreground mode.
// If PocketAgent is already running (managed or externally via gateway.lock), Start returns
// the live Status without spawning a duplicate process.
func (m *Manager) Start(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if m.managedPID > 0 && isPIDRunning(m.managedPID) {
		m.mu.Unlock()
		return m.Status(), nil
	}

	homeDir, _ := m.resolveHomeDir()
	cfgPath := filepath.Join(homeDir, "config.yaml")
	_, effectiveDataDir := m.readConfigHints(cfgPath, homeDir)

	if _, ok := readLiveLockPID(effectiveDataDir, homeDir); ok {
		m.mu.Unlock()
		return m.Status(), nil
	}

	distEntry, err := m.resolveValidatedDistEntry()
	if err != nil {
		m.mu.Unlock()
		return m.Status(), err
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("node runtime not found on PATH: %w", err)
	}

	if _, err := m.InitDefaultConfig(false); err != nil {
		m.mu.Unlock()
		return m.Status(), err
	}

	// Re-read effective data dir in case starter config was just created.
	_, effectiveDataDir = m.readConfigHints(cfgPath, homeDir)
	logDir := filepath.Join(effectiveDataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("create pocketagent log directory: %w", err)
	}

	outLogPath := filepath.Join(logDir, "gateway.log")
	errLogPath := filepath.Join(logDir, "gateway.err")
	outFile, err := os.OpenFile(outLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("open pocketagent stdout log: %w", err)
	}
	errFile, err := os.OpenFile(errLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		_ = outFile.Close()
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("open pocketagent stderr log: %w", err)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)

	cmd := exec.CommandContext(runCtx, nodePath, distEntry, "start", "-f", "-c", cfgPath)
	cmd.Dir = m.vendorDir
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	cmd.Env = m.buildChildEnv(homeDir)

	if err := cmd.Start(); err != nil {
		cancel()
		_ = outFile.Close()
		_ = errFile.Close()
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("start pocketagent gateway: %w", err)
	}

	done := make(chan struct{})
	pid := cmd.Process.Pid
	m.cmd = cmd
	m.cancel = cancel
	m.managedPID = pid
	m.done = done
	m.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		_ = outFile.Close()
		_ = errFile.Close()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
			m.cancel = nil
			m.managedPID = 0
		}
		m.mu.Unlock()
		close(done)
	}()

	// Wait briefly to detect immediate startup failures or lockfile creation.
	deadline := time.NewTimer(1500 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			detail := readLastLogLines(errLogPath, 10)
			if detail != "" {
				return m.Status(), fmt.Errorf("pocketagent exited immediately during startup: %s", detail)
			}
			return m.Status(), errors.New("pocketagent exited immediately during startup")
		case <-ticker.C:
			if lockPID, ok := readLiveLockPID(effectiveDataDir, homeDir); ok && lockPID == pid {
				return m.Status(), nil
			}
		case <-deadline.C:
			return m.Status(), nil
		}
	}
}

// Stop terminates a running PocketAgent gateway (managed by VoidWaifu or tracked via gateway.lock).
func (m *Manager) Stop() (Status, error) {
	m.mu.Lock()
	cmd := m.cmd
	cancel := m.cancel
	managedPID := m.managedPID
	done := m.done
	m.mu.Unlock()

	if cmd != nil && managedPID > 0 {
		_ = terminatePID(managedPID)
		if done != nil {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				if cancel != nil {
					cancel()
				}
				_ = killPID(managedPID)
				select {
				case <-done:
				case <-time.After(2 * time.Second):
				}
			}
		}
		return m.Status(), nil
	}

	homeDir, _ := m.resolveHomeDir()
	cfgPath := filepath.Join(homeDir, "config.yaml")
	_, effectiveDataDir := m.readConfigHints(cfgPath, homeDir)
	if lockPID, ok := readLiveLockPID(effectiveDataDir, homeDir); ok {
		if err := terminatePID(lockPID); err != nil {
			return m.Status(), fmt.Errorf("stop external pocketagent (pid %d): %w", lockPID, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !isPIDRunning(lockPID) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	return m.Status(), nil
}

// TailLogs returns up to the last N lines of PocketAgent's gateway log.
func (m *Manager) TailLogs(lines int) ([]string, error) {
	if lines <= 0 {
		lines = defaultTailLines
	}
	if lines > maxTailLines {
		lines = maxTailLines
	}

	homeDir, _ := m.resolveHomeDir()
	cfgPath := filepath.Join(homeDir, "config.yaml")
	_, effectiveDataDir := m.readConfigHints(cfgPath, homeDir)

	candidates := []string{
		filepath.Join(effectiveDataDir, "logs", "gateway.log"),
		filepath.Join(effectiveDataDir, "logs", "gateway.err"),
		filepath.Join(homeDir, "logs", "gateway.log"),
		filepath.Join(homeDir, "logs", "gateway.err"),
	}

	var logPath string
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Size() > 0 {
			logPath = candidate
			break
		}
	}
	if logPath == "" {
		return []string{}, nil
	}

	f, err := os.Open(logPath)
	if err != nil {
		return nil, fmt.Errorf("open pocketagent log: %w", err)
	}
	defer f.Close()

	ring := make([]string, 0, lines)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if len(ring) < lines {
			ring = append(ring, line)
		} else {
			copy(ring, ring[1:])
			ring[lines-1] = line
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read pocketagent log: %w", err)
	}
	return ring, nil
}

// RunCLI proxies arguments directly to the vendored PocketAgent CLI (`voidwaifu pa ...` / `voidwaifu pocketagent ...`)
// without invoking any shell. Returns the child process exit code.
func (m *Manager) RunCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	distEntry, err := m.resolveValidatedDistEntry()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "voidwaifu pocketagent: %v\n", err)
		return 1
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "voidwaifu pocketagent: node runtime not found on PATH: %v\n", err)
		return 1
	}

	if ctx == nil {
		ctx = context.Background()
	}

	homeDir, _ := m.resolveHomeDir()
	fullArgs := make([]string, 0, 1+len(args))
	fullArgs = append(fullArgs, distEntry)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, nodePath, fullArgs...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = m.buildChildEnv(homeDir)

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		_, _ = fmt.Fprintf(stderr, "voidwaifu pocketagent: %v\n", err)
		return 1
	}
	return 0
}

func (m *Manager) resolveValidatedDistEntry() (string, error) {
	if m.repoRoot == "" || m.vendorDir == "" {
		return "", errors.New("vendored pocketagent directory could not be located")
	}
	if !compat.IsPathUnderParent(m.repoRoot, m.vendorDir) {
		return "", fmt.Errorf("invalid pocketagent vendor directory outside repository root: %s", m.vendorDir)
	}

	distEntry := filepath.Join(m.vendorDir, "dist", "index.js")
	if !compat.IsPathUnderParent(m.vendorDir, distEntry) || !compat.IsPathUnderParent(m.repoRoot, distEntry) {
		return "", fmt.Errorf("invalid pocketagent entrypoint path: %s", distEntry)
	}

	info, err := os.Stat(distEntry)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("vendored pocketagent is not built (missing %s; run npm run build inside %s)", distEntry, m.vendorDir)
	}

	// Verify resolved symlinks remain confined within the repository root.
	realRoot, errRoot := filepath.EvalSymlinks(m.repoRoot)
	realEntry, errEntry := filepath.EvalSymlinks(distEntry)
	if errRoot == nil && errEntry == nil {
		if !compat.IsPathUnderParent(realRoot, realEntry) {
			return "", fmt.Errorf("pocketagent entrypoint symlink escapes repository root: %s", distEntry)
		}
		return realEntry, nil
	}

	absEntry, err := filepath.Abs(distEntry)
	if err != nil {
		return "", err
	}
	return absEntry, nil
}

func (m *Manager) resolveHomeDir() (string, bool) {
	if envHome := strings.TrimSpace(os.Getenv("POCKETAGENT_HOME")); envHome != "" {
		resolved := expandHome(envHome)
		if abs, err := filepath.Abs(resolved); err == nil {
			resolved = abs
		}
		return resolved, isExistingPocketAgentDir(resolved)
	}

	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		legacyDir := filepath.Join(userHome, ".pocketagent")
		if isDir(legacyDir) {
			return legacyDir, true
		}
		if m.voidwaifuDataRoot == "" {
			return legacyDir, false
		}
	}

	if m.voidwaifuDataRoot != "" {
		return filepath.Join(m.voidwaifuDataRoot, "pocketagent"), false
	}
	return filepath.Join(".", "data", "pocketagent"), false
}

func (m *Manager) readConfigHints(cfgPath string, fallbackDataDir string) (int, string) {
	port := defaultAPIPort
	dataDir := fallbackDataDir

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return port, dataDir
	}

	var parsed parsedConfigSubset
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return port, dataDir
	}

	if parsed.Gateway.Port > 0 && parsed.Gateway.Port <= 65535 {
		port = parsed.Gateway.Port
	}
	if strings.TrimSpace(parsed.Gateway.DataDir) != "" {
		expanded := expandHome(strings.TrimSpace(parsed.Gateway.DataDir))
		if abs, err := filepath.Abs(expanded); err == nil {
			dataDir = abs
		} else {
			dataDir = expanded
		}
	}
	return port, dataDir
}

func (m *Manager) inspectRunningState(dataDirs ...string) (bool, int, bool) {
	m.mu.Lock()
	managedPID := m.managedPID
	m.mu.Unlock()

	if managedPID > 0 && isPIDRunning(managedPID) {
		return true, managedPID, true
	}

	if lockPID, ok := readLiveLockPID(dataDirs...); ok {
		return true, lockPID, false
	}
	return false, 0, false
}

func (m *Manager) readUpstreamCommit() string {
	metaPath := filepath.Join(m.vendorDir, "VENDORED_UPSTREAM.json")
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return defaultUpstreamCommit
	}
	var meta upstreamMetadata
	if err := json.Unmarshal(data, &meta); err != nil || strings.TrimSpace(meta.Commit) == "" {
		return defaultUpstreamCommit
	}
	return strings.TrimSpace(meta.Commit)
}

func (m *Manager) resolvedVoidWaifuBinary() string {
	if m.voidwaifuBinary != "" {
		return m.voidwaifuBinary
	}
	if m.repoRoot != "" {
		candidate := filepath.Join(m.repoRoot, "voidwaifu")
		if runtime.GOOS == "windows" {
			candidate += ".exe"
		}
		if fileExists(candidate) {
			return candidate
		}
	}
	return "./voidwaifu"
}

func (m *Manager) buildChildEnv(homeDir string) []string {
	env := os.Environ()
	hasHome := false
	hasVWBin := false
	for _, entry := range env {
		if strings.HasPrefix(entry, "POCKETAGENT_HOME=") {
			hasHome = true
		} else if strings.HasPrefix(entry, "VOIDWAIFU_BINARY=") {
			hasVWBin = true
		}
	}
	if !hasHome && homeDir != "" {
		env = append(env, "POCKETAGENT_HOME="+homeDir)
	}
	if !hasVWBin {
		if bin := m.resolvedVoidWaifuBinary(); bin != "" {
			env = append(env, "VOIDWAIFU_BINARY="+bin)
		}
	}
	return env
}

func resolveRepoAndVendorDir(voidwaifuBinary string) (string, string) {
	candidates := make([]string, 0, 8)
	addCandidate := func(dir string) {
		if dir == "" {
			return
		}
		if abs, err := filepath.Abs(dir); err == nil {
			candidates = append(candidates, abs)
		}
	}

	if voidwaifuBinary != "" && (strings.ContainsRune(voidwaifuBinary, filepath.Separator) || strings.ContainsRune(voidwaifuBinary, '/')) {
		addCandidate(filepath.Dir(voidwaifuBinary))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		addCandidate(filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		cur := wd
		for i := 0; i < 5; i++ {
			addCandidate(cur)
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	if _, srcFile, _, ok := runtime.Caller(0); ok && srcFile != "" {
		// internal/pocketagent/manager.go -> repo root is two levels up
		addCandidate(filepath.Join(filepath.Dir(srcFile), "..", ".."))
	}

	seen := make(map[string]struct{}, len(candidates))
	for _, root := range candidates {
		if _, dup := seen[root]; dup {
			continue
		}
		seen[root] = struct{}{}
		for _, sub := range []string{"vendored", "vendor"} {
			vendorDir := filepath.Join(root, sub, "pocketagent")
			if compat.IsPathUnderParent(root, vendorDir) && fileExists(filepath.Join(vendorDir, "package.json")) {
				return root, vendorDir
			}
		}
	}

	if len(candidates) > 0 {
		root := candidates[0]
		return root, filepath.Join(root, "vendored", "pocketagent")
	}
	return "", ""
}

func readLiveLockPID(dataDirs ...string) (int, bool) {
	seen := make(map[string]struct{}, len(dataDirs))
	for _, dir := range dataDirs {
		if dir == "" {
			continue
		}
		if _, dup := seen[dir]; dup {
			continue
		}
		seen[dir] = struct{}{}

		lockPath := filepath.Join(dir, "gateway.lock")
		data, err := os.ReadFile(lockPath)
		if err != nil {
			continue
		}
		var payload lockFilePayload
		if err := json.Unmarshal(data, &payload); err != nil || payload.PID <= 0 {
			continue
		}
		if isPIDRunning(payload.PID) {
			return payload.PID, true
		}
	}
	return 0, false
}

func isPIDRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func terminatePID(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func killPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func readLastLogLines(path string, maxLines int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return ""
	}
	parts := strings.Split(text, "\n")
	if len(parts) > maxLines {
		parts = parts[len(parts)-maxLines:]
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func expandHome(path string) string {
	if path == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~\\") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, path[2:])
		}
	}
	return path
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func isExistingPocketAgentDir(dir string) bool {
	if !isDir(dir) {
		return false
	}
	return fileExists(filepath.Join(dir, "config.yaml")) ||
		fileExists(filepath.Join(dir, "gateway.lock")) ||
		isDir(filepath.Join(dir, "sessions"))
}
