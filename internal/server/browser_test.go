package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
)

func TestResolveBrowserLaunchURL(t *testing.T) {
	cases := []struct {
		name      string
		cfg       *config.Config
		boundAddr string
		want      string
	}{
		{
			name:      "default loopback auto",
			cfg:       config.DefaultConfig(),
			boundAddr: "127.0.0.1:8000",
			want:      "http://127.0.0.1:8000",
		},
		{
			name:      "wildcard ipv4 maps to 127.0.0.1 with actual bound port",
			cfg:       config.DefaultConfig(),
			boundAddr: "0.0.0.0:18234",
			want:      "http://127.0.0.1:18234",
		},
		{
			name:      "wildcard ipv6 uses localhost by default",
			cfg:       config.DefaultConfig(),
			boundAddr: "[::]:8000",
			want:      "http://localhost:8000",
		},
		{
			name: "wildcard ipv6 avoids localhost when configured",
			cfg: &config.Config{
				Port:                        8000,
				BrowserLaunchHostname:       "auto",
				BrowserLaunchPort:           -1,
				BrowserLaunchAvoidLocalhost: true,
			},
			boundAddr: "[::]:8000",
			want:      "http://[::1]:8000",
		},
		{
			name: "explicit hostname and port override",
			cfg: &config.Config{
				Port:                  8000,
				BrowserLaunchHostname: "st.local",
				BrowserLaunchPort:     9443,
			},
			boundAddr: "127.0.0.1:8000",
			want:      "http://st.local:9443",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveBrowserLaunchURL(tc.cfg, tc.boundAddr)
			if got != tc.want {
				t.Fatalf("ResolveBrowserLaunchURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestShouldAutoLaunchBrowserEnv(t *testing.T) {
	enabledCfg := config.DefaultConfig()
	disabledCfg := config.DefaultConfig()
	disabledCfg.BrowserLaunchEnabled = false

	noEnv := func(string) string { return "" }
	noFile := func(string) bool { return false }

	if ok, _ := shouldAutoLaunchBrowserEnv(enabledCfg, "darwin", noEnv, noFile); !ok {
		t.Fatalf("expected macOS desktop to auto-launch browser by default")
	}
	if ok, _ := shouldAutoLaunchBrowserEnv(enabledCfg, "windows", noEnv, noFile); !ok {
		t.Fatalf("expected Windows desktop to auto-launch browser by default")
	}
	if ok, reason := shouldAutoLaunchBrowserEnv(disabledCfg, "darwin", noEnv, noFile); ok || reason != "disabled" {
		t.Fatalf("expected disabled config to suppress launch, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := shouldAutoLaunchBrowserEnv(enabledCfg, "darwin", func(k string) string {
		if k == "VOIDWAIFU_NO_BROWSER" {
			return "1"
		}
		return ""
	}, noFile); ok || reason != "VOIDWAIFU_NO_BROWSER" {
		t.Fatalf("expected VOIDWAIFU_NO_BROWSER=1 to suppress launch, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := shouldAutoLaunchBrowserEnv(enabledCfg, "darwin", func(k string) string {
		if k == "CI" {
			return "true"
		}
		return ""
	}, noFile); ok || reason != "ci" {
		t.Fatalf("expected CI=true to suppress launch, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := shouldAutoLaunchBrowserEnv(enabledCfg, "linux", noEnv, func(p string) bool {
		return p == "/.dockerenv"
	}); ok || reason != "container" {
		t.Fatalf("expected container /.dockerenv to suppress launch, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := shouldAutoLaunchBrowserEnv(enabledCfg, "linux", noEnv, noFile); ok || reason != "headless" {
		t.Fatalf("expected headless Linux without DISPLAY to suppress launch, got ok=%v reason=%q", ok, reason)
	}
	if ok, _ := shouldAutoLaunchBrowserEnv(enabledCfg, "linux", func(k string) string {
		if k == "DISPLAY" {
			return ":0"
		}
		return ""
	}, noFile); !ok {
		t.Fatalf("expected Linux with DISPLAY=:0 to allow browser launch")
	}
	if ok, _ := shouldAutoLaunchBrowserEnv(enabledCfg, "linux", func(k string) string {
		if k == "TERMUX_VERSION" {
			return "0.118.1"
		}
		return ""
	}, noFile); !ok {
		t.Fatalf("expected Android Termux to allow browser launch")
	}
}

func TestBuildBrowserCommandsAndURLValidation(t *testing.T) {
	noEnv := func(string) string { return "" }
	allBins := func(bin string) (string, error) { return "/usr/bin/" + bin, nil }

	macCmds := buildBrowserCommands("darwin", "http://127.0.0.1:8000", "chrome", noEnv, allBins)
	if len(macCmds) != 2 || strings.Join(macCmds[0], " ") != "open -a Google Chrome http://127.0.0.1:8000" {
		t.Fatalf("unexpected darwin commands: %#v", macCmds)
	}

	winCmds := buildBrowserCommands("windows", "http://127.0.0.1:8000", "edge", noEnv, allBins)
	if len(winCmds) != 2 || winCmds[0][0] != "cmd" || winCmds[1][0] != "rundll32" {
		t.Fatalf("unexpected windows commands: %#v", winCmds)
	}

	linuxCmds := buildBrowserCommands("linux", "http://127.0.0.1:8000", "firefox", noEnv, allBins)
	if len(linuxCmds) != 2 || linuxCmds[0][0] != "firefox" || linuxCmds[1][0] != "xdg-open" {
		t.Fatalf("unexpected linux commands: %#v", linuxCmds)
	}

	if err := OpenBrowserURL("javascript:alert(1)", "default"); err == nil {
		t.Fatalf("expected OpenBrowserURL to reject non-http(s) schemes")
	}
}

func TestListenAndServeAutoLaunchesBrowser(t *testing.T) {
	// Ensure desktop-like env inside CI runners does not block testing the hook itself:
	// when running under CI=true / GITHUB_ACTIONS=true, ShouldAutoLaunchBrowser intentionally skips.
	t.Setenv("VOIDWAIFU_NO_BROWSER", "")
	t.Setenv("CI", "")
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("DOCKER_CONTAINER", "")
	t.Setenv("DISPLAY", ":99")

	dataDir := t.TempDir()
	store, err := compat.OpenStore(dataDir, "")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataRoot = dataDir
	cfg.Host = "127.0.0.1"
	cfg.Port = 0
	cfg.BrowserLaunchEnabled = true
	cfg.BrowserLaunchBrowser = "chrome"

	launched := make(chan [2]string, 1)
	srv := New(Options{
		Config: cfg,
		Store:  store,
		OpenBrowserFunc: func(targetURL, browserApp string) error {
			launched <- [2]string{targetURL, browserApp}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- srv.ListenAndServe(ctx)
	}()

	// If running inside a Docker container (/.dockerenv exists), ShouldAutoLaunchBrowser skips.
	if fileExists("/.dockerenv") {
		cancel()
		<-done
		t.Skip("running inside container (/.dockerenv); auto-launch is intentionally suppressed")
	}

	select {
	case got := <-launched:
		if !strings.HasPrefix(got[0], "http://127.0.0.1:") {
			t.Fatalf("unexpected launch URL %q", got[0])
		}
		if got[1] != "chrome" {
			t.Fatalf("unexpected browser app %q, want chrome", got[1])
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for ListenAndServe to auto-launch browser")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListenAndServe shutdown error: %v", err)
	}
}
