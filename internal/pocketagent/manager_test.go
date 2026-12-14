package pocketagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagerStatusAndCLIVersion(t *testing.T) {
	tmpDir := t.TempDir()
	paHome := filepath.Join(tmpDir, "pa-home")
	t.Setenv("POCKETAGENT_HOME", paHome)

	mgr := NewManager(filepath.Join(tmpDir, "st-data"), "/tmp/fake-voidwaifu")
	if !mgr.Status().Built {
		t.Skip("vendored/pocketagent/dist/index.js not built; run 'npm ci && npm run build' inside vendored/pocketagent to run live gateway supervision test")
	}
	st := mgr.Status()

	if !st.Available {
		t.Fatalf("expected vendored pocketagent to be Available, got %+v", st)
	}
	if st.UpstreamCommit != "b9c4b8e" {
		t.Fatalf("expected UpstreamCommit b9c4b8e, got %q", st.UpstreamCommit)
	}
	if st.APIPort != 18790 || st.DashboardURL != "http://127.0.0.1:18790" {
		t.Fatalf("unexpected default port/url: %d / %s", st.APIPort, st.DashboardURL)
	}
	if len(st.Engines) != 5 || st.Engines[4] != "voidwaifu" {
		t.Fatalf("expected 5 engines ending in voidwaifu, got %v", st.Engines)
	}

	if !st.Built {
		t.Log("vendored/pocketagent/dist/index.js not pre-built; skipping Node CLI --version invocation")
		return
	}

	var out bytes.Buffer
	var errBuf bytes.Buffer
	code := mgr.RunCLI(context.Background(), []string{"--version"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("RunCLI --version exited %d: stderr=%s", code, errBuf.String())
	}
	if strings.TrimSpace(out.String()) == "" {
		t.Fatalf("expected non-empty version output from RunCLI")
	}
}

func TestManagerConfigLifecycleAndInPlaceProtection(t *testing.T) {
	tmpDir := t.TempDir()
	paHome := filepath.Join(tmpDir, "existing-pa")
	if err := os.MkdirAll(paHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POCKETAGENT_HOME", paHome)

	mgr := NewManager(filepath.Join(tmpDir, "st-data"), "/usr/local/bin/voidwaifu")

	// Initially no config exists.
	_, exists, err := mgr.GetConfigYAML()
	if err != nil || exists {
		t.Fatalf("expected missing config, got exists=%v err=%v", exists, err)
	}

	// Write an existing user config (simulating pre-existing ~/.pocketagent/config.yaml).
	existingYAML := "defaultEngine: claude\ngateway:\n  port: 19991\nbots: []\n"
	if err := mgr.SaveConfigYAML(existingYAML); err != nil {
		t.Fatalf("SaveConfigYAML failed: %v", err)
	}

	// Status should detect in-place upgrade and custom port.
	st := mgr.Status()
	if !st.InPlaceUpgraded {
		t.Fatalf("expected InPlaceUpgraded=true when config.yaml exists")
	}
	if st.APIPort != 19991 || st.DashboardURL != "http://127.0.0.1:19991" {
		t.Fatalf("expected port 19991 from config, got %d / %s", st.APIPort, st.DashboardURL)
	}

	// InitDefaultConfig(false) MUST NOT overwrite existing config!
	cfgPath, err := mgr.InitDefaultConfig(false)
	if err != nil {
		t.Fatalf("InitDefaultConfig(false) failed: %v", err)
	}
	if cfgPath != mgr.ConfigPath() {
		t.Fatalf("unexpected cfgPath %s", cfgPath)
	}
	got, exists, err := mgr.GetConfigYAML()
	if err != nil || !exists || got != existingYAML {
		t.Fatalf("InitDefaultConfig(false) clobbered existing config: got=%q", got)
	}

	// Invalid YAML should be rejected cleanly.
	if err := mgr.SaveConfigYAML("not: [valid: yaml"); err == nil {
		t.Fatalf("expected invalid YAML to be rejected")
	}

	// InitDefaultConfig(true) overwrites with VoidWaifu starter config.
	if _, err := mgr.InitDefaultConfig(true); err != nil {
		t.Fatalf("InitDefaultConfig(true) failed: %v", err)
	}
	got, exists, err = mgr.GetConfigYAML()
	if err != nil || !exists || !strings.Contains(got, "voidwaifu") {
		t.Fatalf("expected starter config referencing voidwaifu, got=%q err=%v", got, err)
	}
}

func TestManagerExternalLockDetectionAndTailLogs(t *testing.T) {
	tmpDir := t.TempDir()
	paHome := filepath.Join(tmpDir, "pa-home")
	logDir := filepath.Join(paHome, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POCKETAGENT_HOME", paHome)

	// Simulate an externally running PocketAgent daemon via gateway.lock pointing to current test PID.
	lockData, _ := json.Marshal(lockFilePayload{PID: os.Getpid(), StartedAt: 1700000000000})
	if err := os.WriteFile(filepath.Join(paHome, "gateway.lock"), lockData, 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(filepath.Join(tmpDir, "st-data"), "")
	st := mgr.Status()
	if !st.Running || st.PID != os.Getpid() || st.ManagedByVoidWaifu || !st.InPlaceUpgraded {
		t.Fatalf("expected external running PID detection, got %+v", st)
	}

	// Verify TailLogs returns the last N lines.
	if err := os.WriteFile(filepath.Join(logDir, "gateway.log"), []byte("line1\nline2\nline3\nline4\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	lines, err := mgr.TailLogs(2)
	if err != nil {
		t.Fatalf("TailLogs failed: %v", err)
	}
	if len(lines) != 2 || lines[0] != "line3" || lines[1] != "line4" {
		t.Fatalf("unexpected TailLogs result: %v", lines)
	}
}

func TestManagerStartStopSupervisedGateway(t *testing.T) {
	// Reserve an ephemeral free port so we never collide with a running PocketAgent instance.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	tmpDir := t.TempDir()
	paHome := filepath.Join(tmpDir, "pa-supervised")
	t.Setenv("POCKETAGENT_HOME", paHome)

	mgr := NewManager(filepath.Join(tmpDir, "st-data"), "/tmp/fake-voidwaifu")
	if !mgr.Status().Built {
		t.Skip("vendored/pocketagent/dist/index.js not built; run 'npm ci && npm run build' inside vendored/pocketagent to run live gateway supervision test")
	}
	cfg := fmt.Sprintf(`defaultEngine: "voidwaifu"
gateway:
  port: %d
  dataDir: %q
  logLevel: "info"
  logFormat: "json"
engines:
  default: "voidwaifu"
  voidwaifu:
    binary: "/tmp/fake-voidwaifu"
bots: []
`, port, paHome)

	if err := mgr.SaveConfigYAML(cfg); err != nil {
		t.Fatalf("SaveConfigYAML failed: %v", err)
	}

	st, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = mgr.Stop()
	})

	if !st.Running || !st.ManagedByVoidWaifu || st.PID <= 0 {
		t.Fatalf("expected running managed gateway, got %+v", st)
	}
	if st.APIPort != port {
		t.Fatalf("expected APIPort %d, got %d", port, st.APIPort)
	}

	// Poll /api/status briefly until the HTTP server finishes binding.
	statusURL := fmt.Sprintf("http://127.0.0.1:%d/api/status", port)
	var resp *http.Response
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = http.Get(statusURL)
		if err == nil && resp.StatusCode == http.StatusOK {
			break
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK {
		logs, _ := mgr.TailLogs(50)
		t.Fatalf("PocketAgent /api/status did not become ready (err=%v): logs=%v", err, logs)
	}
	defer resp.Body.Close()

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}
	if body["defaultEngine"] != "voidwaifu" {
		t.Fatalf("expected defaultEngine=voidwaifu from live gateway, got %v", body["defaultEngine"])
	}

	stopped, err := mgr.Stop()
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if stopped.Running {
		t.Fatalf("expected gateway stopped, got %+v", stopped)
	}
}
