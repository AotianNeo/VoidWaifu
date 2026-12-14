package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadBrowserLaunchDefaultsAndOverrides(t *testing.T) {
	t.Setenv("VOIDWAIFU_NO_BROWSER", "")
	t.Setenv("VOIDWAIFU_BROWSERLAUNCH_ENABLED", "")
	t.Setenv("SILLYTAVERN_BROWSERLAUNCH_ENABLED", "")
	t.Setenv("VOIDWAIFU_BROWSERLAUNCH_BROWSER", "")
	t.Setenv("VOIDWAIFU_BROWSERLAUNCH_HOSTNAME", "")
	t.Setenv("VOIDWAIFU_BROWSERLAUNCH_PORT", "")

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.yaml")

	cfg, err := Load(cfgPath, tmp)
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}
	if !cfg.BrowserLaunchEnabled {
		t.Fatalf("expected BrowserLaunchEnabled=true by default to match SillyTavern")
	}
	if cfg.BrowserLaunchBrowser != "default" || cfg.BrowserLaunchHostname != "auto" || cfg.BrowserLaunchPort != -1 {
		t.Fatalf("unexpected browserLaunch defaults: %+v", cfg)
	}

	yamlContent := "browserLaunch:\n  enabled: false\n  browser: firefox\n  hostname: st.local\n  port: 9001\n  avoidLocalhost: true\n"
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	cfg2, err := Load(cfgPath, tmp)
	if err != nil {
		t.Fatalf("Load yaml: %v", err)
	}
	if cfg2.BrowserLaunchEnabled || cfg2.BrowserLaunchBrowser != "firefox" || cfg2.BrowserLaunchHostname != "st.local" || cfg2.BrowserLaunchPort != 9001 || !cfg2.BrowserLaunchAvoidLocalhost {
		t.Fatalf("YAML browserLaunch fields not loaded properly: %+v", cfg2)
	}

	t.Setenv("VOIDWAIFU_BROWSERLAUNCH_ENABLED", "true")
	t.Setenv("VOIDWAIFU_NO_BROWSER", "1")
	cfg3, err := Load(cfgPath, tmp)
	if err != nil {
		t.Fatalf("Load env override: %v", err)
	}
	if cfg3.BrowserLaunchEnabled {
		t.Fatalf("VOIDWAIFU_NO_BROWSER=1 must override browserLaunch.enabled")
	}
}
