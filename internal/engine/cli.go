package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"voidwaifu/internal/compat"
	"voidwaifu/internal/config"
)

// RunCLI executes VoidWaifu CLI subcommands (exec, rpc, characters, chats, worldinfo, presets,
// prompt, version, help) and returns the process exit code.
func RunCLI(ctx context.Context, cfg *config.Config, store *compat.Store, eng *Engine, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if eng == nil {
		eng = NewEngine(cfg, store, nil)
	}
	if store == nil && eng != nil {
		store = eng.Store
	}

	if len(args) == 0 {
		printCLIHelp(stdout)
		return 0
	}

	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	subArgs := args[1:]

	switch cmd {
	case "help", "-h", "--help":
		printCLIHelp(stdout)
		return 0
	case "version", "-v", "--version":
		if err := writePrettyJSON(stdout, config.GetVersion()); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "rpc":
		if err := eng.ServeRPC(ctx, stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "rpc error: %v\n", err)
			return 1
		}
		return 0
	case "exec":
		return runCLIExec(ctx, eng, subArgs, stdin, stdout, stderr)
	case "prompt":
		return runCLIPrompt(eng, subArgs, stdin, stdout, stderr)
	case "characters", "character", "char":
		return runCLICharacters(store, subArgs, stdout, stderr)
	case "chats", "chat":
		return runCLIChats(store, subArgs, stdout, stderr)
	case "worldinfo", "worlds", "world":
		return runCLIWorldInfo(store, eng, subArgs, stdout, stderr)
	case "presets", "preset":
		return runCLIPresets(store, eng, subArgs, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\nRun 'voidwaifu help' for usage.\n", args[0])
		return 2
	}
}

// ---------------------------------------------------------------------------
// exec & prompt build subcommands
// ---------------------------------------------------------------------------

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			*m = append(*m, trimmed)
		}
	}
	return nil
}

type optionalFloat64Flag struct {
	set bool
	val float64
}

func (f *optionalFloat64Flag) String() string {
	if !f.set {
		return ""
	}
	return strconv.FormatFloat(f.val, 'f', -1, 64)
}

func (f *optionalFloat64Flag) Set(s string) error {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return err
	}
	f.val = v
	f.set = true
	return nil
}

func (f *optionalFloat64Flag) Ptr() *float64 {
	if !f.set {
		return nil
	}
	v := f.val
	return &v
}

type execCLIFlags struct {
	opts     ExecOptions
	jsonMode bool
}

func parseExecFlags(name string, args []string, stdin io.Reader, stderr io.Writer) (*execCLIFlags, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		character       string
		chatFile        string
		preset          string
		worlds          multiStringFlag
		provider        string
		model           string
		baseURL         string
		apiKey          string
		transport       string
		sandbox         string
		workDir         string
		reasoningEffort string
		temperature     optionalFloat64Flag
		maxTokens       int
		maxContext      int
		userName        string
		persona         string
		dryRun          bool
		ephemeral       bool
		jsonMode        bool
		outputLastMsg   string
	)

	fs.StringVar(&character, "character", "", "Character name or avatar filename")
	fs.StringVar(&character, "c", "", "Character name or avatar filename (shorthand)")
	fs.StringVar(&chatFile, "chat", "", "Chat JSONL filename")
	fs.StringVar(&preset, "preset", "", "OpenAI preset name")
	fs.Var(&worlds, "world", "World Info book name (repeatable or comma-separated)")
	fs.StringVar(&provider, "provider", "", "Provider (codex, openai, anthropic, claude-cli, grok-cli, agy-cli, google, openrouter, deepseek, ollama, custom)")
	fs.StringVar(&model, "model", "", "Model identifier")
	fs.StringVar(&baseURL, "base-url", "", "Override upstream API base URL (passed via child env)")
	fs.StringVar(&apiKey, "api-key", "", "Override API key (passed via child env, never logged)")
	fs.StringVar(&transport, "transport", "auto", "Execution transport (auto|cli|http)")
	fs.StringVar(&sandbox, "sandbox", "", "CLI sandbox mode (danger-full-access|workspace-write|read-only)")
	fs.StringVar(&workDir, "work-dir", "", "Working directory for local CLI command execution")
	fs.StringVar(&workDir, "C", "", "Working directory for local CLI command execution (shorthand)")
	fs.StringVar(&reasoningEffort, "reasoning-effort", "", "CLI reasoning effort (none|minimal|low|medium|high|xhigh|max)")
	fs.Var(&temperature, "temperature", "Sampling temperature override")
	fs.IntVar(&maxTokens, "max-tokens", 0, "Maximum response tokens")
	fs.IntVar(&maxContext, "max-context", 0, "Maximum context window tokens")
	fs.StringVar(&userName, "user", "", "User display name")
	fs.StringVar(&persona, "persona", "", "User persona description")
	fs.BoolVar(&dryRun, "dry-run", false, "Compile prompt without invoking CLI engine or writing chat")
	fs.BoolVar(&ephemeral, "ephemeral", false, "Do not persist turn messages to chat JSONL")
	fs.BoolVar(&jsonMode, "json", false, "Emit Codex-CLI-style NDJSON lifecycle events to stdout")
	fs.StringVar(&outputLastMsg, "output-last-message", "", "Write final assistant message atomically to path")
	fs.StringVar(&outputLastMsg, "o", "", "Write final assistant message atomically to path (shorthand)")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	promptText := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if promptText == "-" {
		raw, err := readAllStdin(stdin)
		if err != nil {
			return nil, fmt.Errorf("read stdin prompt: %w", err)
		}
		promptText = raw
	} else if promptText == "" && isPipedReader(stdin) {
		raw, err := readAllStdin(stdin)
		if err != nil {
			return nil, fmt.Errorf("read piped stdin prompt: %w", err)
		}
		promptText = raw
	}

	return &execCLIFlags{
		opts: ExecOptions{
			Character:         character,
			ChatFile:          chatFile,
			Prompt:            promptText,
			Preset:            preset,
			Worlds:            []string(worlds),
			Provider:          provider,
			Model:             model,
			BaseURL:           baseURL,
			APIKey:            apiKey,
			Transport:         transport,
			Sandbox:           sandbox,
			WorkDir:           workDir,
			ReasoningEffort:   reasoningEffort,
			Temperature:       temperature.Ptr(),
			MaxTokens:         maxTokens,
			MaxContext:        maxContext,
			UserName:          userName,
			Persona:           persona,
			DryRun:            dryRun,
			Ephemeral:         ephemeral,
			OutputLastMessage: outputLastMsg,
		},
		jsonMode: jsonMode,
	}, nil
}

func runCLIExec(ctx context.Context, eng *Engine, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	parsed, err := parseExecFlags("exec", args, stdin, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if parsed.jsonMode {
		var mu sync.Mutex
		_, runErr := eng.RunTurn(ctx, parsed.opts, func(ev Event) {
			raw, mErr := json.Marshal(ev)
			if mErr != nil {
				return
			}
			raw = append(raw, '\n')
			mu.Lock()
			_, _ = stdout.Write(raw)
			mu.Unlock()
		})
		if runErr != nil {
			return 1
		}
		return 0
	}

	// Plain text streaming mode.
	var (
		mu          sync.Mutex
		streamedLen int
		lastChar    byte
	)
	res, runErr := eng.RunTurn(ctx, parsed.opts, func(ev Event) {
		if ev.Type != "item.delta" || ev.Data == nil {
			return
		}
		content, _ := ev.Data["content"].(string)
		if content == "" {
			return
		}
		mu.Lock()
		_, _ = io.WriteString(stdout, content)
		streamedLen += len(content)
		lastChar = content[len(content)-1]
		mu.Unlock()
	})
	if runErr != nil {
		fmt.Fprintf(stderr, "error: %v\n", runErr)
		return 1
	}

	if parsed.opts.DryRun && res != nil && res.Prompt != nil {
		fmt.Fprintf(stderr, "[dry-run] character=%s preset=%s provider=%s routed_via=%s model=%s messages=%d est_tokens=%d dropped_history=%d worlds_matched=%d\n",
			res.Character, res.Preset, res.Provider, res.RoutedVia, res.Model,
			len(res.Prompt.Messages), res.Prompt.EstimatedTokens, res.Prompt.DroppedHistory, len(res.Prompt.MatchedWorlds))
		if err := writePrettyJSON(stdout, res.Prompt); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if streamedLen == 0 && res != nil && res.Content != "" {
		_, _ = io.WriteString(stdout, res.Content)
		streamedLen = len(res.Content)
		lastChar = res.Content[len(res.Content)-1]
	}
	if streamedLen > 0 && lastChar != '\n' {
		_, _ = io.WriteString(stdout, "\n")
	}
	return 0
}

func runCLIPrompt(eng *Engine, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.ToLower(strings.TrimSpace(args[0])) != "build" {
		fmt.Fprintln(stderr, "usage: voidwaifu prompt build [exec flags] [prompt]")
		return 2
	}
	parsed, err := parseExecFlags("prompt build", args[1:], stdin, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	built, _, _, _, err := eng.BuildPromptForTurn(parsed.opts)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := writePrettyJSON(stdout, built); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// characters, chats, worldinfo, presets subcommands
// ---------------------------------------------------------------------------

func runCLICharacters(store *compat.Store, args []string, stdout, stderr io.Writer) int {
	if store == nil || store.Characters == nil {
		fmt.Fprintln(stderr, "error: character store unavailable")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: voidwaifu characters <list|get <name>>")
		return 2
	}
	switch strings.ToLower(args[0]) {
	case "list":
		chars, err := store.Characters.List()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if chars == nil {
			chars = []*compat.CharacterCard{}
		}
		if err := writePrettyJSON(stdout, chars); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "get":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: voidwaifu characters get <name>")
			return 2
		}
		card, err := store.Characters.Get(strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if err := writePrettyJSON(stdout, card); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown characters subcommand %q\n", args[0])
		return 2
	}
}

func runCLIChats(store *compat.Store, args []string, stdout, stderr io.Writer) int {
	if store == nil || store.Chats == nil {
		fmt.Fprintln(stderr, "error: chat store unavailable")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: voidwaifu chats <list <char>|get <char> <file>|search [--character <char>] [--limit <n>] <query>>")
		return 2
	}
	switch strings.ToLower(args[0]) {
	case "list":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: voidwaifu chats list <character>")
			return 2
		}
		chats, err := store.Chats.ListChats(strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if chats == nil {
			chats = []compat.ChatFileInfo{}
		}
		if err := writePrettyJSON(stdout, chats); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "get":
		if len(args) < 3 {
			fmt.Fprintln(stderr, "usage: voidwaifu chats get <character> <file>")
			return 2
		}
		res, err := store.Chats.GetChat(args[1], args[2])
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if err := writePrettyJSON(stdout, res); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "search":
		fs := flag.NewFlagSet("chats search", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var charFilter string
		var limit int
		fs.StringVar(&charFilter, "character", "", "Optional character filter")
		fs.StringVar(&charFilter, "c", "", "Optional character filter (shorthand)")
		fs.IntVar(&limit, "limit", 50, "Maximum search hits")
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		query := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if query == "" {
			fmt.Fprintln(stderr, "usage: voidwaifu chats search [--character <char>] [--limit <n>] <query>")
			return 2
		}
		hits, err := store.Chats.SearchChats(charFilter, query, limit)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if hits == nil {
			hits = []compat.ChatSearchHit{}
		}
		if err := writePrettyJSON(stdout, hits); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown chats subcommand %q\n", args[0])
		return 2
	}
}

func runCLIWorldInfo(store *compat.Store, eng *Engine, args []string, stdout, stderr io.Writer) int {
	if store == nil || store.Worlds == nil {
		fmt.Fprintln(stderr, "error: world info store unavailable")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: voidwaifu worldinfo <list|get <name>|scan [flags] <text...>>")
		return 2
	}
	switch strings.ToLower(args[0]) {
	case "list":
		worlds, err := store.Worlds.List()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if worlds == nil {
			worlds = []string{}
		}
		if err := writePrettyJSON(stdout, worlds); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "get":
		if len(args) < 2 {
			fmt.Fprintln(stderr, "usage: voidwaifu worldinfo get <name>")
			return 2
		}
		book, err := store.Worlds.Get(strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if err := writePrettyJSON(stdout, book); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "scan":
		fs := flag.NewFlagSet("worldinfo scan", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var (
			charName        string
			worlds          multiStringFlag
			scanDepth       int
			tokenBudget     int
			caseSensitive   bool
			matchWholeWords bool
		)
		fs.StringVar(&charName, "character", "", "Include character embedded and linked world books")
		fs.StringVar(&charName, "c", "", "Include character embedded and linked world books (shorthand)")
		fs.Var(&worlds, "world", "World book name (repeatable or comma-separated)")
		fs.IntVar(&scanDepth, "depth", 4, "Scan depth")
		fs.IntVar(&tokenBudget, "budget", 0, "Token budget (0 = unlimited)")
		fs.BoolVar(&caseSensitive, "case-sensitive", false, "Case-sensitive key matching")
		fs.BoolVar(&matchWholeWords, "whole-words", true, "Match whole words only")
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}

		var char *compat.CharacterCard
		if strings.TrimSpace(charName) != "" {
			var err error
			char, err = store.Characters.Get(charName)
			if err != nil {
				fmt.Fprintf(stderr, "error: load character %q: %v\n", charName, err)
				return 1
			}
		}

		books := eng.ResolveWorlds(char, []string(worlds))
		texts := fs.Args()
		matches := compat.ScanWorldInfo(books, texts, compat.WorldScanOptions{
			ScanDepth:       scanDepth,
			TokenBudget:     tokenBudget,
			CaseSensitive:   caseSensitive,
			MatchWholeWords: matchWholeWords,
		})
		if matches == nil {
			matches = []compat.WorldScanMatch{}
		}
		if err := writePrettyJSON(stdout, map[string]any{"matches": matches}); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown worldinfo subcommand %q\n", args[0])
		return 2
	}
}

func runCLIPresets(store *compat.Store, eng *Engine, args []string, stdout, stderr io.Writer) int {
	if store == nil || store.Presets == nil {
		fmt.Fprintln(stderr, "error: preset store unavailable")
		return 1
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: voidwaifu presets <list|get [name]>")
		return 2
	}
	switch strings.ToLower(args[0]) {
	case "list":
		presets, err := store.Presets.ListOpenAI()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if presets == nil {
			presets = []string{}
		}
		if err := writePrettyJSON(stdout, presets); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	case "get":
		if len(args) < 2 {
			preset, _ := eng.ResolvePreset("")
			if err := writePrettyJSON(stdout, preset); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
			return 0
		}
		preset, err := store.Presets.GetOpenAI(strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if err := writePrettyJSON(stdout, preset); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown presets subcommand %q\n", args[0])
		return 2
	}
}

// ---------------------------------------------------------------------------
// Helpers & usage documentation
// ---------------------------------------------------------------------------

func writePrettyJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func isPipedReader(r io.Reader) bool {
	if r == nil {
		return false
	}
	f, ok := r.(*os.File)
	if !ok {
		return true
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) == 0
}

func readAllStdin(r io.Reader) (string, error) {
	if r == nil {
		return "", nil
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

func printCLIHelp(w io.Writer) {
	fmt.Fprint(w, `VoidWaifu — Pure-Go SillyTavern-Compatible CLI Execution Engine

Usage:
  voidwaifu <command> [flags] [args]

Commands:
  exec [flags] [prompt]        Execute a turn through local CLI engines (codex/claude/grok/agy)
  rpc                          Start persistent JSON-RPC 2.0 stdio daemon for agent orchestrators
  prompt build [flags] [text]  Compile and inspect prompt JSON without calling an LLM
  characters list              List all PNG character cards as JSON
  characters get <name>        Inspect a character card by name or avatar filename
  chats list <char>            List chat JSONL files for a character
  chats get <char> <file>      Read messages from a chat JSONL file
  chats search [flags] <q>     Search chat messages across characters
  worldinfo list               List all World Info lorebooks
  worldinfo get <name>         Inspect a World Info lorebook
  worldinfo scan [flags] <txt> Scan World Info triggers against input texts
  presets list                 List OpenAI prompt presets
  presets get [name]           Inspect an OpenAI preset (or active default)
  version                      Print VoidWaifu version metadata as JSON
  help                         Show this usage guide

Exec Flags:
  -c, --character <name>       Character name or avatar filename
      --chat <file>            Existing chat JSONL file (defaults to latest or creates new)
      --preset <name>          OpenAI preset override
      --world <name>           Extra World Info book (repeatable or comma-separated)
      --provider <name>        Provider (codex, openai, anthropic, claude-cli, grok-cli, agy-cli)
      --model <id>             Model identifier passed to backing CLI engine
      --base-url <url>         Upstream base URL forwarded via child process environment
      --api-key <key>          API key forwarded via child process environment (never argv)
      --transport <mode>       Transport mode (auto|cli|http)
      --sandbox <mode>         Codex sandbox (read-only|workspace-write|danger-full-access)
      --reasoning-effort <lvl> Reasoning effort (none|minimal|low|medium|high|xhigh|max)
      --temperature <float>    Sampling temperature override
      --max-tokens <int>       Maximum output tokens
      --max-context <int>      Maximum context window tokens
      --user <name>            User display name
      --persona <text>         User persona text
      --dry-run                Assemble prompt only; do not invoke CLI engine or save chat
      --ephemeral              Run turn without saving messages to chat JSONL
      --json                   Emit NDJSON Codex-CLI-style lifecycle events on stdout
  -o, --output-last-message    Write final assistant reply atomically to file
`)
}
