package server

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"voidwaifu/internal/config"
)

// ResolveBrowserLaunchURL computes the SillyTavern-compatible URL to open in the user's browser
// based on browserLaunch.* config settings and the actual bound listener address.
func ResolveBrowserLaunchURL(cfg *config.Config, boundAddr string) string {
	boundHost, boundPortStr, err := net.SplitHostPort(boundAddr)
	if err != nil {
		boundHost = strings.TrimSpace(cfg.Host)
		if boundHost == "" {
			boundHost = "127.0.0.1"
		}
		boundPortStr = strconv.Itoa(cfg.Port)
	}

	portStr := boundPortStr
	if cfg != nil && cfg.BrowserLaunchPort > 0 {
		portStr = strconv.Itoa(cfg.BrowserLaunchPort)
	} else if portStr == "" || portStr == "0" {
		if cfg != nil && cfg.Port > 0 {
			portStr = strconv.Itoa(cfg.Port)
		} else {
			portStr = "8000"
		}
	}

	host := ""
	if cfg != nil {
		host = strings.TrimSpace(cfg.BrowserLaunchHostname)
	}
	if host == "" || strings.EqualFold(host, "auto") {
		switch boundHost {
		case "", "0.0.0.0", "127.0.0.1":
			host = "127.0.0.1"
		case "::", "::1":
			if cfg != nil && cfg.BrowserLaunchAvoidLocalhost {
				host = "::1"
			} else {
				host = "localhost"
			}
		default:
			host = boundHost
		}
	}

	// Strip optional brackets if user configured "[::1]" directly; net.JoinHostPort re-adds them cleanly.
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return "http://" + net.JoinHostPort(host, portStr)
}

// ShouldAutoLaunchBrowser reports whether VoidWaifu should automatically open the user's browser
// on server startup, skipping disabled configs, CI pipelines, containers, and headless Linux sessions.
func ShouldAutoLaunchBrowser(cfg *config.Config) (bool, string) {
	return shouldAutoLaunchBrowserEnv(cfg, runtime.GOOS, os.Getenv, fileExists)
}

func shouldAutoLaunchBrowserEnv(
	cfg *config.Config,
	goos string,
	getenv func(string) string,
	exists func(string) bool,
) (bool, string) {
	if cfg == nil || !cfg.BrowserLaunchEnabled {
		return false, "disabled"
	}
	if envTruthy(getenv("VOIDWAIFU_NO_BROWSER")) {
		return false, "VOIDWAIFU_NO_BROWSER"
	}
	if envTruthy(getenv("CI")) || envTruthy(getenv("GITHUB_ACTIONS")) {
		return false, "ci"
	}
	if envTruthy(getenv("DOCKER_CONTAINER")) || (exists != nil && exists("/.dockerenv")) {
		return false, "container"
	}
	if goos == "linux" {
		hasDesktop := strings.TrimSpace(getenv("DISPLAY")) != "" ||
			strings.TrimSpace(getenv("WAYLAND_DISPLAY")) != "" ||
			strings.TrimSpace(getenv("WSL_DISTRO_NAME")) != "" ||
			strings.TrimSpace(getenv("TERMUX_VERSION")) != "" ||
			strings.TrimSpace(getenv("ANDROID_ROOT")) != ""
		if !hasDesktop {
			return false, "headless"
		}
	}
	return true, ""
}

// OpenBrowserURL launches the given http/https URL in the user's configured or default system browser.
// Commands are executed directly without a shell and detached so server startup is never blocked.
func OpenBrowserURL(targetURL, browserApp string) error {
	parsed, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("invalid browser launch URL %q", targetURL)
	}
	safeURL := parsed.String()
	app := strings.TrimSpace(browserApp)
	if strings.EqualFold(app, "default") {
		app = ""
	}

	candidates := buildBrowserCommands(runtime.GOOS, safeURL, app, os.Getenv, exec.LookPath)
	if len(candidates) == 0 {
		return fmt.Errorf("no browser opener available on %s", runtime.GOOS)
	}

	var lastErr error
	for _, spec := range candidates {
		cmd := exec.Command(spec[0], spec[1:]...)
		if err := cmd.Start(); err == nil {
			go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
			return nil
		} else {
			lastErr = err
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("failed to launch browser for %s", safeURL)
}

func buildBrowserCommands(
	goos string,
	safeURL string,
	browserApp string,
	getenv func(string) string,
	lookPath func(string) (string, error),
) [][]string {
	var cmds [][]string
	lowerApp := strings.ToLower(strings.TrimSpace(browserApp))

	switch goos {
	case "darwin":
		if lowerApp != "" {
			macApp := browserApp
			switch lowerApp {
			case "chrome", "google-chrome":
				macApp = "Google Chrome"
			case "firefox":
				macApp = "Firefox"
			case "edge", "msedge":
				macApp = "Microsoft Edge"
			case "brave":
				macApp = "Brave Browser"
			case "safari":
				macApp = "Safari"
			}
			cmds = append(cmds, []string{"open", "-a", macApp, safeURL})
		}
		cmds = append(cmds, []string{"open", safeURL})

	case "windows":
		if lowerApp != "" {
			winApp := browserApp
			switch lowerApp {
			case "chrome", "google-chrome":
				winApp = "chrome"
			case "firefox":
				winApp = "firefox"
			case "edge", "msedge":
				winApp = "msedge"
			case "brave":
				winApp = "brave"
			}
			cmds = append(cmds, []string{"cmd", "/c", "start", "", winApp, safeURL})
		}
		cmds = append(cmds, []string{"rundll32", "url.dll,FileProtocolHandler", safeURL})

	case "android":
		cmds = append(cmds,
			[]string{"termux-open-url", safeURL},
			[]string{"am", "start", "-a", "android.intent.action.VIEW", "-d", safeURL},
		)

	default: // linux and BSDs
		if strings.TrimSpace(getenv("TERMUX_VERSION")) != "" || strings.TrimSpace(getenv("ANDROID_ROOT")) != "" {
			cmds = append(cmds,
				[]string{"termux-open-url", safeURL},
				[]string{"am", "start", "-a", "android.intent.action.VIEW", "-d", safeURL},
			)
		}
		if strings.TrimSpace(getenv("WSL_DISTRO_NAME")) != "" {
			if _, err := lookPath("wslview"); err == nil {
				cmds = append(cmds, []string{"wslview", safeURL})
			}
			if _, err := lookPath("cmd.exe"); err == nil {
				cmds = append(cmds, []string{"cmd.exe", "/c", "start", "", safeURL})
			}
		}
		if lowerApp != "" {
			var bins []string
			switch lowerApp {
			case "chrome", "google-chrome":
				bins = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}
			case "firefox":
				bins = []string{"firefox"}
			case "edge", "msedge":
				bins = []string{"microsoft-edge", "microsoft-edge-stable"}
			case "brave":
				bins = []string{"brave-browser", "brave"}
			default:
				bins = []string{browserApp}
			}
			for _, bin := range bins {
				if _, err := lookPath(bin); err == nil {
					cmds = append(cmds, []string{bin, safeURL})
					break
				}
			}
		}
		cmds = append(cmds, []string{"xdg-open", safeURL})
	}

	return cmds
}

func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
