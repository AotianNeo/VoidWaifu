package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config holds the runtime configuration for VoidWaifu, compatible with existing SillyTavern config.yaml files.
type Config struct {
	ExtensionsEnabled             bool
	EnableServerPlugins           bool
	EnableServerPluginsAutoUpdate bool
	ServerPluginsDir              string
	DataRoot                      string
	ConfigPath                    string
	Port                          int
	Host                          string
	Listen                        bool
	WhitelistMode                 bool
	Whitelist                     []string
	BasicAuthMode                 bool
	BasicAuthUser                 BasicAuthUser
	EnableUserAccounts            bool
	EnableCORSProxy               bool
	BrowserLaunchEnabled          bool
	BrowserLaunchBrowser          string
	BrowserLaunchHostname         string
	BrowserLaunchPort             int
	BrowserLaunchAvoidLocalhost   bool
	RequestProxyEnabled           bool
	RequestProxyURL               string
	AllowKeysExposure             bool
	Raw                           map[string]any
}

// BasicAuthUser stores optional HTTP Basic Auth credentials.
type BasicAuthUser struct {
	Username string
	Password string
}

// DefaultConfig returns sensible VoidWaifu defaults.
func DefaultConfig() *Config {
	return &Config{
		ExtensionsEnabled:           true,
		ServerPluginsDir:            "plugins",
		DataRoot:                    "data",
		ConfigPath:                  "config.yaml",
		Port:                        8000,
		Host:                        "127.0.0.1",
		Listen:                      false,
		WhitelistMode:               true,
		Whitelist:                   []string{"::1", "127.0.0.1"},
		BasicAuthMode:               false,
		EnableUserAccounts:          false,
		EnableCORSProxy:             false,
		BrowserLaunchEnabled:        true,
		BrowserLaunchBrowser:        "default",
		BrowserLaunchHostname:       "auto",
		BrowserLaunchPort:           -1,
		BrowserLaunchAvoidLocalhost: false,
		AllowKeysExposure:           false,
		Raw:                         map[string]any{},
	}
}

// Load reads config.yaml (falling back to default/config.yaml) and merges VOIDWAIFU_* / SILLYTAVERN_* environment overrides.
func Load(configPath string, dataRootOverride string) (*Config, error) {
	cfg := DefaultConfig()

	if configPath == "" {
		if envPath := firstEnv("VOIDWAIFU_CONFIGPATH", "SILLYTAVERN_CONFIGPATH"); envPath != "" {
			configPath = envPath
		} else {
			configPath = "config.yaml"
		}
	}
	cfg.ConfigPath = configPath

	// Load default/config.yaml first if present, then overlay user config.yaml.
	raw := map[string]any{}
	if defaultBytes, err := os.ReadFile(filepath.Join("default", "config.yaml")); err == nil {
		_ = yaml.Unmarshal(defaultBytes, &raw)
		// The bundled SillyTavern template enables auto-update. Require explicit opt-in.
		delete(raw, "enableServerPluginsAutoUpdate")
	}
	if userBytes, err := os.ReadFile(configPath); err == nil {
		var userMap map[string]any
		if err := yaml.Unmarshal(userBytes, &userMap); err != nil {
			return nil, fmt.Errorf("parse %s: %w", configPath, err)
		}
		mergeMaps(raw, userMap)
	}
	cfg.Raw = raw

	if v, ok := getString(raw, "dataRoot"); ok && v != "" {
		cfg.DataRoot = v
	}
	if v, ok := getInt(raw, "port"); ok && v > 0 {
		cfg.Port = v
	}
	if v, ok := getBool(raw, "listen"); ok {
		cfg.Listen = v
	}
	if v, ok := getBool(raw, "whitelistMode"); ok {
		cfg.WhitelistMode = v
	}
	if wl, ok := getStringSlice(raw, "whitelist"); ok && len(wl) > 0 {
		cfg.Whitelist = wl
	}
	if v, ok := getBool(raw, "basicAuthMode"); ok {
		cfg.BasicAuthMode = v
	}
	if u, ok := getString(raw, "basicAuthUser.username"); ok {
		cfg.BasicAuthUser.Username = u
	}
	if p, ok := getString(raw, "basicAuthUser.password"); ok {
		cfg.BasicAuthUser.Password = p
	}
	if v, ok := getBool(raw, "enableUserAccounts"); ok {
		cfg.EnableUserAccounts = v
	}
	if v, ok := getBool(raw, "enableCorsProxy"); ok {
		cfg.EnableCORSProxy = v
	}
	if v, ok := getBool(raw, "browserLaunch.enabled"); ok {
		cfg.BrowserLaunchEnabled = v
	}
	if v, ok := getString(raw, "browserLaunch.browser"); ok && strings.TrimSpace(v) != "" {
		cfg.BrowserLaunchBrowser = strings.TrimSpace(v)
	}
	if v, ok := getString(raw, "browserLaunch.hostname"); ok && strings.TrimSpace(v) != "" {
		cfg.BrowserLaunchHostname = strings.TrimSpace(v)
	}
	if v, ok := getInt(raw, "browserLaunch.port"); ok {
		cfg.BrowserLaunchPort = v
	}
	if v, ok := getBool(raw, "browserLaunch.avoidLocalhost"); ok {
		cfg.BrowserLaunchAvoidLocalhost = v
	}
	if v, ok := getBool(raw, "allowKeysExposure"); ok {
		cfg.AllowKeysExposure = v
	}
	if v, ok := getBool(raw, "requestProxy.enabled"); ok {
		cfg.RequestProxyEnabled = v
	}
	if v, ok := getString(raw, "requestProxy.url"); ok {
		cfg.RequestProxyURL = v
	}

	if v, ok := getString(raw, "pluginsDir"); ok && strings.TrimSpace(v) != "" {
		cfg.ServerPluginsDir = strings.TrimSpace(v)
	}
	if v := firstEnv("VOIDWAIFU_PLUGINSDIR"); v != "" {
		cfg.ServerPluginsDir = v
	}
	if v, ok := getBool(raw, "enableServerPluginsAutoUpdate"); ok {
		cfg.EnableServerPluginsAutoUpdate = v
	}
	if v := firstEnv("VOIDWAIFU_ENABLESERVERPLUGINSAUTOUPDATE", "SILLYTAVERN_ENABLESERVERPLUGINSAUTOUPDATE"); v != "" {
		cfg.EnableServerPluginsAutoUpdate = parseBool(v)
	}
	if v, ok := getBool(raw, "enableServerPlugins"); ok {
		cfg.EnableServerPlugins = v
	}
	if v := firstEnv("VOIDWAIFU_ENABLESERVERPLUGINS", "SILLYTAVERN_ENABLESERVERPLUGINS"); v != "" {
		cfg.EnableServerPlugins = parseBool(v)
	}
	if v, ok := getBool(raw, "extensions.enabled"); ok {
		cfg.ExtensionsEnabled = v
	}
	if v := firstEnv("VOIDWAIFU_EXTENSIONS_ENABLED", "SILLYTAVERN_EXTENSIONS_ENABLED"); v != "" {
		cfg.ExtensionsEnabled = parseBool(v)
	}
	// Environment variable overrides (VOIDWAIFU_* takes priority over SILLYTAVERN_*)
	if v := firstEnv("VOIDWAIFU_DATAROOT", "SILLYTAVERN_DATAROOT"); v != "" {
		cfg.DataRoot = v
	}
	if v := firstEnv("VOIDWAIFU_PORT", "SILLYTAVERN_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			cfg.Port = p
		}
	}
	if v := firstEnv("VOIDWAIFU_LISTEN", "SILLYTAVERN_LISTEN"); v != "" {
		cfg.Listen = parseBool(v)
	}
	if v := firstEnv("VOIDWAIFU_WHITELISTMODE", "SILLYTAVERN_WHITELISTMODE"); v != "" {
		cfg.WhitelistMode = parseBool(v)
	}
	if v := firstEnv("VOIDWAIFU_ENABLEUSERACCOUNTS", "SILLYTAVERN_ENABLEUSERACCOUNTS"); v != "" {
		cfg.EnableUserAccounts = parseBool(v)
	}
	if v := firstEnv("VOIDWAIFU_ALLOWKEYSEXPOSURE", "SILLYTAVERN_ALLOWKEYSEXPOSURE"); v != "" {
		cfg.AllowKeysExposure = parseBool(v)
	}
	if v := firstEnv("VOIDWAIFU_BROWSERLAUNCH_ENABLED", "SILLYTAVERN_BROWSERLAUNCH_ENABLED"); v != "" {
		cfg.BrowserLaunchEnabled = parseBool(v)
	}
	if v := firstEnv("VOIDWAIFU_NO_BROWSER"); v != "" && parseBool(v) {
		cfg.BrowserLaunchEnabled = false
	}
	if v := firstEnv("VOIDWAIFU_BROWSERLAUNCH_BROWSER", "SILLYTAVERN_BROWSERLAUNCH_BROWSER"); v != "" {
		cfg.BrowserLaunchBrowser = v
	}
	if v := firstEnv("VOIDWAIFU_BROWSERLAUNCH_HOSTNAME", "SILLYTAVERN_BROWSERLAUNCH_HOSTNAME"); v != "" {
		cfg.BrowserLaunchHostname = v
	}
	if v := firstEnv("VOIDWAIFU_BROWSERLAUNCH_PORT", "SILLYTAVERN_BROWSERLAUNCH_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			cfg.BrowserLaunchPort = p
		}
	}
	if v := firstEnv("VOIDWAIFU_BROWSERLAUNCH_AVOIDLOCALHOST", "SILLYTAVERN_BROWSERLAUNCH_AVOIDLOCALHOST"); v != "" {
		cfg.BrowserLaunchAvoidLocalhost = parseBool(v)
	}

	if dataRootOverride != "" {
		cfg.DataRoot = dataRootOverride
	}
	absDataRoot, err := filepath.Abs(cfg.DataRoot)
	if err == nil {
		cfg.DataRoot = absDataRoot
	}

	if cfg.Listen {
		cfg.Host = "0.0.0.0"
	} else {
		cfg.Host = "127.0.0.1"
	}

	return cfg, nil
}

// GetAny returns a nested dotted config value from Raw YAML, checking VOIDWAIFU_* and SILLYTAVERN_* env vars first.
func (c *Config) GetAny(dotKey string, fallback any) any {
	envSuffix := strings.ToUpper(strings.ReplaceAll(dotKey, ".", "_"))
	if v := firstEnv("VOIDWAIFU_"+envSuffix, "SILLYTAVERN_"+envSuffix); v != "" {
		return v
	}
	if v, ok := lookupPath(c.Raw, dotKey); ok {
		return v
	}
	return fallback
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func mergeMaps(dst, src map[string]any) {
	for k, v := range src {
		if srcMap, ok := v.(map[string]any); ok {
			if dstMap, ok := dst[k].(map[string]any); ok {
				mergeMaps(dstMap, srcMap)
				continue
			}
		}
		dst[k] = v
	}
}

func lookupPath(root map[string]any, dotKey string) (any, bool) {
	if root == nil {
		return nil, false
	}
	parts := strings.Split(dotKey, ".")
	var cur any = root
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func getString(root map[string]any, dotKey string) (string, bool) {
	v, ok := lookupPath(root, dotKey)
	if !ok || v == nil {
		return "", false
	}
	return fmt.Sprint(v), true
}

func getInt(root map[string]any, dotKey string) (int, bool) {
	v, ok := lookupPath(root, dotKey)
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case string:
		p, err := strconv.Atoi(strings.TrimSpace(n))
		return p, err == nil
	default:
		return 0, false
	}
}

func getBool(root map[string]any, dotKey string) (bool, bool) {
	v, ok := lookupPath(root, dotKey)
	if !ok || v == nil {
		return false, false
	}
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		return parseBool(b), true
	default:
		return false, false
	}
}

func getStringSlice(root map[string]any, dotKey string) ([]string, bool) {
	v, ok := lookupPath(root, dotKey)
	if !ok || v == nil {
		return nil, false
	}
	switch arr := v.(type) {
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			out = append(out, fmt.Sprint(item))
		}
		return out, true
	case []string:
		return arr, true
	default:
		return nil, false
	}
}
