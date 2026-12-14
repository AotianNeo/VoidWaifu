package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
	"voidwaifu/internal/engine"
	"voidwaifu/internal/llm"
	"voidwaifu/internal/multiagent"
	"voidwaifu/internal/pocketagent"
	syncpkg "voidwaifu/internal/sync"
)

func runExtendedSubcommand(
	ctx context.Context,
	cfg *config.Config,
	store *compat.Store,
	eng *engine.Engine,
	rooms *multiagent.Orchestrator,
	syncMgr *syncpkg.Manager,
	paMgr *pocketagent.Manager,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) (handled bool, code int) {
	if len(args) == 0 {
		return false, 0
	}
	switch args[0] {
	case "engines":
		return true, runEnginesCLI(stdout)
	case "room", "rooms":
		return true, runRoomCLI(ctx, rooms, args[1:], stdin, stdout, stderr)
	case "sync":
		return true, runSyncCLI(ctx, syncMgr, args[1:], stdout, stderr)
	case "pa", "pocketagent":
		return true, paMgr.RunCLI(ctx, args[1:], stdin, stdout, stderr)
	case "help", "-h", "--help":
		printExtendedHelp(stdout)
		return true, 0
	default:
		return false, 0
	}
}

func runEnginesCLI(stdout io.Writer) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{
		"cli_only":    true,
		"direct_http": false,
		"detected":    llm.DetectCLIProviders(),
		"drivers":     multiagent.DetectAvailableDrivers(),
		"routing": map[string]string{
			"openai":     "codex",
			"codex":      "codex",
			"openrouter": "codex",
			"deepseek":   "codex",
			"custom":     "codex",
			"anthropic":  "claude",
			"claude":     "claude",
			"grok":       "grok",
			"xai":        "grok",
			"google":     "agy",
			"gemini":     "agy",
			"agy":        "agy",
		},
	})
	return 0
}

func runRoomCLI(ctx context.Context, rooms *multiagent.Orchestrator, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: voidwaifu room <list|get|create|messages|run> [flags]")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "list":
		list, err := rooms.ListRooms()
		if err != nil {
			fmt.Fprintf(stderr, "room list error: %v\n", err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"rooms": list})
		return 0

	case "get":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: voidwaifu room get <room-id>")
			return 2
		}
		room, err := rooms.GetRoom(rest[0])
		if err != nil {
			fmt.Fprintf(stderr, "room get error: %v\n", err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(room)
		return 0

	case "messages":
		if len(rest) == 0 {
			fmt.Fprintln(stderr, "Usage: voidwaifu room messages <room-id>")
			return 2
		}
		hdr, msgs, err := rooms.GetRoomMessages(rest[0])
		if err != nil {
			fmt.Fprintf(stderr, "room messages error: %v\n", err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"header": hdr, "messages": msgs})
		return 0

	case "create":
		fs := flag.NewFlagSet("room create", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "Multi-Agent Group", "room display name")
		mode := fs.String("mode", string(multiagent.ModeRoundRobin), "orchestration mode (round_robin|natural|autonomous|manual)")
		agentsRaw := fs.String("agents", "Codex:codex,Claude:claude", "comma-separated Name:driver[:character] list")
		maxRounds := fs.Int("max-rounds", 4, "default autonomous rounds")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		var participants []multiagent.AgentParticipant
		for _, spec := range strings.Split(*agentsRaw, ",") {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				continue
			}
			parts := strings.Split(spec, ":")
			ag := multiagent.AgentParticipant{
				Name:    strings.TrimSpace(parts[0]),
				Driver:  multiagent.DriverCodex,
				Enabled: true,
			}
			if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
				ag.Driver = multiagent.AgentDriver(strings.TrimSpace(parts[1]))
			}
			if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
				ag.Character = strings.TrimSpace(parts[2])
			}
			participants = append(participants, ag)
		}
		saved, err := rooms.SaveRoom(&multiagent.Room{
			Name:          *name,
			Mode:          multiagent.OrchestrationMode(*mode),
			Agents:        participants,
			MaxAutoRounds: *maxRounds,
		})
		if err != nil {
			fmt.Fprintf(stderr, "room create error: %v\n", err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(saved)
		return 0

	case "run":
		fs := flag.NewFlagSet("room run", flag.ContinueOnError)
		fs.SetOutput(stderr)
		roomID := fs.String("room", "", "room ID")
		mode := fs.String("mode", "", "override mode")
		target := fs.String("agent", "", "target specific agent ID")
		rounds := fs.Int("rounds", 0, "number of multi-agent turns (1-20)")
		userName := fs.String("user", "", "user display name")
		dryRun := fs.Bool("dry-run", false, "assemble prompt without calling CLI engine")
		ephemeral := fs.Bool("ephemeral", false, "do not persist room messages")
		jsonOut := fs.Bool("json", false, "emit NDJSON RoomEvent stream")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if strings.TrimSpace(*roomID) == "" {
			fmt.Fprintln(stderr, "room run error: --room is required")
			return 2
		}
		prompt := strings.Join(fs.Args(), " ")
		if prompt == "-" {
			b, err := io.ReadAll(stdin)
			if err != nil {
				fmt.Fprintf(stderr, "read stdin: %v\n", err)
				return 1
			}
			prompt = strings.TrimSpace(string(b))
		}

		enc := json.NewEncoder(stdout)
		var lastAgent string
		onEvent := func(ev multiagent.RoomEvent) {
			if *jsonOut {
				_ = enc.Encode(ev)
				return
			}
			switch ev.Type {
			case multiagent.EventAgentTurnStarted:
				if lastAgent != "" {
					fmt.Fprintln(stdout)
				}
				fmt.Fprintf(stdout, "[%s (%s)]: ", ev.AgentName, ev.Driver)
				lastAgent = ev.AgentID
			case multiagent.EventAgentDelta:
				if m, ok := ev.Data.(map[string]any); ok {
					if c, ok := m["content"].(string); ok && c != "" {
						fmt.Fprint(stdout, c)
					}
				}
			}
		}

		res, err := rooms.Run(ctx, multiagent.RunOptions{
			RoomID:        *roomID,
			Prompt:        prompt,
			UserName:      *userName,
			Mode:          multiagent.OrchestrationMode(*mode),
			TargetAgentID: *target,
			Rounds:        *rounds,
			DryRun:        *dryRun,
			Ephemeral:     *ephemeral,
		}, onEvent)
		if !*jsonOut && lastAgent != "" {
			fmt.Fprintln(stdout)
		}
		if err != nil {
			fmt.Fprintf(stderr, "room run error: %v\n", err)
			return 1
		}
		if *dryRun && !*jsonOut {
			pretty := json.NewEncoder(stdout)
			pretty.SetIndent("", "  ")
			_ = pretty.Encode(res)
		}
		return 0

	default:
		fmt.Fprintf(stderr, "unknown room subcommand: %s\n", sub)
		return 2
	}
}

func runSyncCLI(ctx context.Context, syncMgr *syncpkg.Manager, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: voidwaifu sync <status|configure|init|push|pull|sync|rotate|audit> [flags]")
		return 2
	}
	sub := args[0]
	rest := args[1:]
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")

	switch sub {
	case "status":
		_ = enc.Encode(syncMgr.Status())
		return 0

	case "audit":
		report, err := syncMgr.AuditSecurity(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "sync audit error: %v\n", err)
			return 1
		}
		_ = enc.Encode(report)
		return 0

	case "configure":
		fs := flag.NewFlagSet("sync configure", flag.ContinueOnError)
		fs.SetOutput(stderr)
		provider := fs.String("provider", "gdrive", "remote provider (gdrive|gcs|local)")
		localDir := fs.String("local-dir", "", "directory for local mirror backend")
		gcsBucket := fs.String("gcs-bucket", "", "GCS bucket name")
		gcsPrefix := fs.String("gcs-prefix", "voidwaifu", "GCS object prefix")
		gdriveSpace := fs.String("gdrive-space", "appDataFolder", "Google Drive space (appDataFolder|drive)")
		gdriveFolder := fs.String("gdrive-folder", "", "optional Google Drive folder ID")
		includeSecrets := fs.Bool("include-secrets", false, "explicitly include secrets.json under isolated domain")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		cfg := syncpkg.SyncConfig{
			Provider:       *provider,
			IncludeSecrets: *includeSecrets,
		}
		switch strings.ToLower(strings.TrimSpace(*provider)) {
		case "local":
			cfg.Local = &syncpkg.LocalConfig{RootDir: *localDir}
		case "gcs":
			cfg.GCS = &syncpkg.GCSConfig{Bucket: *gcsBucket, Prefix: *gcsPrefix}
		case "gdrive":
			cfg.GDrive = &syncpkg.GDriveConfig{Space: *gdriveSpace, FolderID: *gdriveFolder}
		}
		if err := syncMgr.Configure(cfg); err != nil {
			fmt.Fprintf(stderr, "sync configure error: %v\n", err)
			return 1
		}
		_ = enc.Encode(syncMgr.Status())
		return 0

	case "init":
		pass := strings.TrimSpace(os.Getenv("VOIDWAIFU_SYNC_PASSPHRASE"))
		fs := flag.NewFlagSet("sync init", flag.ContinueOnError)
		fs.SetOutput(stderr)
		passFlag := fs.String("passphrase", "", "vault passphrase (prefer VOIDWAIFU_SYNC_PASSPHRASE env)")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *passFlag != "" {
			pass = *passFlag
		}
		recoveryKey, st, err := syncMgr.InitVault(ctx, pass)
		if err != nil {
			fmt.Fprintf(stderr, "sync init error: %v\n", err)
			return 1
		}
		_ = enc.Encode(map[string]any{"recovery_key": recoveryKey, "status": st})
		return 0

	case "push", "pull", "sync", "rotate":
		pass := strings.TrimSpace(os.Getenv("VOIDWAIFU_SYNC_PASSPHRASE"))
		rec := strings.TrimSpace(os.Getenv("VOIDWAIFU_SYNC_RECOVERY_KEY"))
		fs := flag.NewFlagSet("sync "+sub, flag.ContinueOnError)
		fs.SetOutput(stderr)
		purge := fs.Bool("purge-prior", false, "for rotate: re-seal all active blobs and purge prior epoch keys")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if pass == "" || rec == "" {
			fmt.Fprintln(stderr, "sync error: set VOIDWAIFU_SYNC_PASSPHRASE and VOIDWAIFU_SYNC_RECOVERY_KEY in environment")
			return 2
		}
		if _, err := syncMgr.Unlock(ctx, pass, rec); err != nil {
			fmt.Fprintf(stderr, "sync unlock error: %v\n", err)
			return 1
		}
		defer syncMgr.Lock()

		switch sub {
		case "push":
			stats, err := syncMgr.Push(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "sync push error: %v\n", err)
				return 1
			}
			_ = enc.Encode(stats)
		case "pull":
			stats, err := syncMgr.Pull(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "sync pull error: %v\n", err)
				return 1
			}
			_ = enc.Encode(stats)
		case "sync":
			stats, err := syncMgr.Sync(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "sync error: %v\n", err)
				return 1
			}
			_ = enc.Encode(stats)
		case "rotate":
			st, err := syncMgr.RotateEpoch(ctx, *purge)
			if err != nil {
				fmt.Fprintf(stderr, "sync rotate error: %v\n", err)
				return 1
			}
			_ = enc.Encode(st)
		}
		return 0

	default:
		fmt.Fprintf(stderr, "unknown sync subcommand: %s\n", sub)
		return 2
	}
}

func printExtendedHelp(w io.Writer) {
	fmt.Fprintf(w, `VoidWaifu v%s — Master Multi-Agent Engine & Codex/Claude CLI Execution Runtime

Usage:
  voidwaifu [global flags] [command] [command flags]

Core Commands:
  serve                         Start the Go HTTP + SSE server and embedded Web UI (default)
  exec [flags] [prompt]         Headless Codex-style turn execution (--json NDJSON stream)
  rpc                           Persistent JSON-RPC 2.0 stdio daemon for external Agent frameworks
  room <list|create|run|...>    Multi-Agent group conversations (Codex + Claude + Grok + Agy + Cards)
  sync <status|init|sync|...>   Zero-knowledge post-quantum Google Cloud encrypted sync (Drive / GCS)
  pa | pocketagent <args...>    Drop-in in-place replacement proxy for vendored PocketAgent Gateway
  engines                       Inspect detected local CLI execution engines & routing table
  import-st [flags]             Scan and safely import an existing SillyTavern installation
  characters <list|get>         Inspect SillyTavern-compatible V2/V3 PNG character cards
  chats <list|get|search>       Inspect SillyTavern-compatible .jsonl chat histories
  worldinfo <list|get|scan>     Inspect and test World Info lorebooks
  presets <list|get>            Inspect SillyTavern OpenAI presets
  prompt build [flags]          Assemble and inspect final prompt + World Info matches
  version                       Print build and git metadata

CLI-Engine-Only Routing:
  OpenAI / OpenAI-compatible    -> codex CLI
  Anthropic / Claude-compatible -> claude CLI
  Grok / xAI                    -> grok CLI
  Antigravity / Google          -> agy CLI

Global Flags:
  --config <path>               Path to config.yaml
  --data-root <dir>             SillyTavern/VoidWaifu data root directory
  --user <handle>               User handle (default: default-user)
  --port <port>                 HTTP server port (default: 8000)
  --host <addr>                 Bind host (default: 127.0.0.1)
  --listen                      Listen on 0.0.0.0
  --no-browser                  Disable automatically opening the Web UI in your browser
  --browser <name>              Browser to launch (default, chrome, firefox, edge, brave, safari)
  --no-import-prompt            Skip the first-run SillyTavern auto-scan terminal prompt
  --dev-web <dir>               Serve web UI from disk instead of embedded bundle
`, config.AppVersion)
}
