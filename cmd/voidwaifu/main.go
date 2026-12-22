package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	"voidwaifu/internal/server"
	syncpkg "voidwaifu/internal/sync"
)

type globalFlags struct {
	configPath string
	dataRoot   string
	userHandle string
	port       int
	portSet    bool
	host       string
	hostSet    bool
	listen         bool
	listenSet      bool
	devWebDir         string
	noImportPrompt    bool
	browserLaunchSet      bool
	browserLaunch         bool
	browserApp            string
	browserAppSet         bool
	enableServerPlugins   bool
	enableServerPluginsSet bool
	extensionsEnabled     bool
	extensionsEnabledSet  bool
	pluginsDir            string
	pluginsDirSet         bool
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(rawArgs []string) int {
	llm.EnsureRuntimeEnv()

	gf, remaining, err := parseGlobalFlags(rawArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "voidwaifu: %v\n", err)
		return 2
	}

	cfg, err := config.Load(gf.configPath, gf.dataRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "voidwaifu: load config: %v\n", err)
		return 1
	}

	if gf.portSet {
		if gf.port <= 0 || gf.port > 65535 {
			fmt.Fprintf(os.Stderr, "voidwaifu: invalid port %d\n", gf.port)
			return 2
		}
		cfg.Port = gf.port
	}
	if gf.listenSet {
		cfg.Listen = gf.listen
		if cfg.Listen {
			cfg.Host = "0.0.0.0"
		} else {
			cfg.Host = "127.0.0.1"
		}
	}
	if gf.hostSet {
		cfg.Host = gf.host
	}
	if gf.browserLaunchSet {
		cfg.BrowserLaunchEnabled = gf.browserLaunch
	}
	if gf.browserAppSet {
		cfg.BrowserLaunchBrowser = gf.browserApp
	}
	if gf.enableServerPluginsSet {
		cfg.EnableServerPlugins = gf.enableServerPlugins
	}
	if gf.extensionsEnabledSet {
		cfg.ExtensionsEnabled = gf.extensionsEnabled
	}
	if gf.pluginsDirSet {
		cfg.ServerPluginsDir = gf.pluginsDir
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		// Restore default OS signal handling immediately so a second Ctrl+C force-exits without delay.
		stop()
	}()

	// Fast-path stateless commands without touching data directories.
	if len(remaining) > 0 {
		switch remaining[0] {
		case "help", "-h", "--help":
			printExtendedHelp(os.Stdout)
			return 0
		case "engines":
			return runEnginesCLI(os.Stdout)
		case "import-st":
			return runImportSTSubcommand(cfg.DataRoot, gf.userHandle, remaining[1:], os.Stdin, os.Stdout, os.Stderr)
		case "version", "-v", "--version":
			return engine.RunCLI(ctx, cfg, nil, nil, remaining, os.Stdin, os.Stdout, os.Stderr)
		}
	}

	// On first interactive startup of serve mode, scan for existing local SillyTavern
	// directories and ask the user whether to safely import their data.
	if len(remaining) == 0 || remaining[0] == "serve" {
		maybePromptSillyTavernImport(cfg.DataRoot, gf.userHandle, gf.noImportPrompt, os.Stdin, os.Stdout)
	}

	store, err := compat.OpenStore(cfg.DataRoot, gf.userHandle)
	if err != nil {
		fmt.Fprintf(os.Stderr, "voidwaifu: open data store (%s): %v\n", cfg.DataRoot, err)
		return 1
	}

	proxyURL := ""
	if cfg.RequestProxyEnabled {
		proxyURL = cfg.RequestProxyURL
	}
	llmClient := llm.NewClient(proxyURL)
	eng := engine.NewEngine(cfg, store, llmClient)
	rooms := multiagent.NewOrchestrator(eng)
	syncMgr := syncpkg.NewManager(store.Dirs.Root)
	exePath, _ := os.Executable()
	paMgr := pocketagent.NewManager(cfg.DataRoot, exePath)

	// Default (no subcommand) or explicit "serve" runs the HTTP + SSE web server.
	if len(remaining) == 0 || remaining[0] == "serve" {
		if len(remaining) > 1 && (remaining[1] == "-h" || remaining[1] == "--help" || remaining[1] == "help") {
			printExtendedHelp(os.Stdout)
			return 0
		}
		if len(remaining) > 1 {
			fmt.Fprintf(os.Stderr, "voidwaifu: unexpected argument for serve: %s\n", remaining[1])
			return 2
		}

		srv := server.New(server.Options{
			Config:      cfg,
			Store:       store,
			Engine:      eng,
			Rooms:       rooms,
			Sync:        syncMgr,
			PocketAgent: paMgr,
			DevWebDir:   gf.devWebDir,
		})
		if err := srv.ListenAndServe(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "voidwaifu: server error: %v\n", err)
			return 1
		}
		return 0
	}

	if handled, code := runExtendedSubcommand(ctx, cfg, store, eng, rooms, syncMgr, paMgr, remaining, os.Stdin, os.Stdout, os.Stderr); handled {
		return code
	}

	return engine.RunCLI(ctx, cfg, store, eng, remaining, os.Stdin, os.Stdout, os.Stderr)
}

func isStatelessCLICommand(cmd string) bool {
	switch cmd {
	case "version", "-v", "--version", "help", "-h", "--help":
		return true
	default:
		return false
	}
}

// parseGlobalFlags extracts VoidWaifu global flags whether placed before or after a subcommand,
// preserving all remaining subcommand arguments in original order.
func parseGlobalFlags(args []string) (globalFlags, []string, error) {
	var gf globalFlags
	rest := make([]string, 0, len(args))

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}

		if !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, arg)
			continue
		}

		// Split --flag=value or -flag=value
		name := arg
		val := ""
		hasEq := false
		if eqIdx := strings.IndexByte(arg, '='); eqIdx > 0 {
			name = arg[:eqIdx]
			val = arg[eqIdx+1:]
			hasEq = true
		}

		canonical := strings.TrimPrefix(strings.TrimPrefix(name, "-"), "-")
		consumeValue := func() (string, error) {
			if hasEq {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", name)
			}
			i++
			return args[i], nil
		}

		switch canonical {
		case "config":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.configPath = v
		case "data-root":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.dataRoot = v
		case "user":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.userHandle = v
		case "port":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			p, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return gf, nil, fmt.Errorf("invalid --port value %q: %w", v, err)
			}
			gf.port = p
			gf.portSet = true
		case "host":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.host = strings.TrimSpace(v)
			gf.hostSet = true
		case "listen":
			if hasEq {
				b, err := strconv.ParseBool(strings.TrimSpace(val))
				if err != nil {
					return gf, nil, fmt.Errorf("invalid --listen value %q: %w", val, err)
				}
				gf.listen = b
			} else {
				gf.listen = true
			}
			gf.listenSet = true
		case "dev-web":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.devWebDir = v
		case "no-import-prompt":
			gf.noImportPrompt = true
		case "no-browser":
			gf.browserLaunch = false
			gf.browserLaunchSet = true
		case "browser-launch-enabled", "browserlaunchenabled":
			if hasEq {
				b, err := strconv.ParseBool(strings.TrimSpace(val))
				if err != nil {
					return gf, nil, fmt.Errorf("invalid --browser-launch-enabled value %q: %w", val, err)
				}
				gf.browserLaunch = b
			} else {
				gf.browserLaunch = true
			}
			gf.browserLaunchSet = true
		case "browser":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			trimmed := strings.TrimSpace(v)
			if strings.EqualFold(trimmed, "false") || trimmed == "0" || strings.EqualFold(trimmed, "none") || strings.EqualFold(trimmed, "off") {
				gf.browserLaunch = false
				gf.browserLaunchSet = true
			} else {
				gf.browserApp = trimmed
				gf.browserAppSet = true
				gf.browserLaunch = true
				gf.browserLaunchSet = true
			}
		case "enable-server-plugins", "enableserverplugins":
			if hasEq {
				b, err := strconv.ParseBool(strings.TrimSpace(val))
				if err != nil {
					return gf, nil, fmt.Errorf("invalid --enable-server-plugins value %q: %w", val, err)
				}
				gf.enableServerPlugins = b
			} else {
				gf.enableServerPlugins = true
			}
			gf.enableServerPluginsSet = true
		case "no-extensions":
			gf.extensionsEnabled = false
			gf.extensionsEnabledSet = true
		case "plugins-dir", "pluginsdir":
			v, err := consumeValue()
			if err != nil {
				return gf, nil, err
			}
			gf.pluginsDir = strings.TrimSpace(v)
			gf.pluginsDirSet = true
		default:
			rest = append(rest, arg)
		}
	}

	return gf, rest, nil
}
