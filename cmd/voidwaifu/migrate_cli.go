package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"voidwaifu/internal/compat"
)

func isInteractiveTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// maybePromptSillyTavernImport scans common local SillyTavern directories on first startup
// in an interactive terminal and asks the user whether to copy their data safely into VoidWaifu.
func maybePromptSillyTavernImport(dataRoot, userHandle string, disabled bool, stdin *os.File, stdout io.Writer) {
	if disabled || !isInteractiveTTY(stdin) {
		return
	}
	if !compat.ShouldPromptMigration(dataRoot, userHandle) {
		return
	}
	candidates := compat.ScanSillyTavernDirs(dataRoot)
	if len(candidates) == 0 {
		return
	}

	fmt.Fprintln(stdout)
	fmt.Fprintln(stdout, "  Detected existing SillyTavern installation(s):")
	for i, c := range candidates {
		fmt.Fprintf(stdout, "    [%d] %s (%s)\n", i+1, c.RootPath, formatCandidateSummary(c))
	}
	fmt.Fprintln(stdout)

	reader := bufio.NewReader(stdin)
	chosenIdx := 0
	if len(candidates) == 1 {
		fmt.Fprint(stdout, "  Import SillyTavern data into VoidWaifu (safe copy, original untouched)? [Y/n]: ")
		line, err := reader.ReadString('\n')
		if err != nil && strings.TrimSpace(line) == "" {
			return
		}
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans == "n" || ans == "no" {
			_ = compat.DismissMigration(dataRoot)
			fmt.Fprintln(stdout, "  Skipped SillyTavern import (you can run 'voidwaifu import-st' anytime).")
			return
		}
	} else {
		fmt.Fprintf(stdout, "  Select installation to import [1-%d], or 'n' to skip (default: 1): ", len(candidates))
		line, err := reader.ReadString('\n')
		if err != nil && strings.TrimSpace(line) == "" {
			return
		}
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans == "n" || ans == "no" {
			_ = compat.DismissMigration(dataRoot)
			fmt.Fprintln(stdout, "  Skipped SillyTavern import (you can run 'voidwaifu import-st' anytime).")
			return
		}
		if ans != "" && ans != "y" && ans != "yes" {
			idx, convErr := strconv.Atoi(ans)
			if convErr != nil || idx < 1 || idx > len(candidates) {
				fmt.Fprintln(stdout, "  Invalid selection; skipping import for now.")
				return
			}
			chosenIdx = idx - 1
		}
	}

	selected := candidates[chosenIdx]
	res, err := compat.ImportSillyTavernData(selected.RootPath, dataRoot, userHandle, compat.ImportOptions{
		IncludeSecrets: true,
		Overwrite:      false,
	})
	if err != nil {
		fmt.Fprintf(stdout, "  Warning: SillyTavern import failed: %v\n", err)
		return
	}
	fmt.Fprintf(stdout, "  Imported %d item(s) in %dms: %d characters, %d chats, %d worlds, %d presets, %d groups.\n\n",
		res.TotalCopied, res.DurationMs, res.Characters, res.Chats, res.Worlds, res.Presets, res.Groups)
}

func runImportSTSubcommand(dataRoot, userHandle string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import-st", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		fromPath  string
		overwrite bool
		noSecrets bool
		listOnly  bool
	)
	fs.StringVar(&fromPath, "from", "", "Path to SillyTavern root, data/, or data/default-user directory")
	fs.BoolVar(&overwrite, "overwrite", false, "Overwrite existing files in VoidWaifu data directory")
	fs.BoolVar(&noSecrets, "no-secrets", false, "Do not copy secrets.json")
	fs.BoolVar(&listOnly, "scan", false, "Scan and list detected SillyTavern directories without importing")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fromPath == "" && fs.NArg() > 0 {
		fromPath = fs.Arg(0)
	}

	if listOnly || fromPath == "" {
		cands := compat.ScanSillyTavernDirs(dataRoot)
		if len(cands) == 0 {
			fmt.Fprintln(stdout, "No local SillyTavern installations detected. Pass --from /path/to/SillyTavern to import manually.")
			return 0
		}
		fmt.Fprintln(stdout, "Detected SillyTavern installation(s):")
		for i, c := range cands {
			fmt.Fprintf(stdout, "  [%d] %s (%s)\n", i+1, c.RootPath, formatCandidateSummary(c))
		}
		if listOnly {
			return 0
		}
		fromPath = cands[0].RootPath
	}

	res, err := compat.ImportSillyTavernData(fromPath, dataRoot, userHandle, compat.ImportOptions{
		IncludeSecrets: !noSecrets,
		Overwrite:      overwrite,
	})
	if err != nil {
		fmt.Fprintf(stderr, "voidwaifu import-st: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Imported SillyTavern data from %s -> %s (%d copied, %d skipped, %dms):\n",
		res.SourcePath, res.TargetPath, res.TotalCopied, res.Skipped, res.DurationMs)
	fmt.Fprintf(stdout, "  characters=%d chats=%d worlds=%d presets=%d groups=%d group_chats=%d settings=%v secrets=%v\n",
		res.Characters, res.Chats, res.Worlds, res.Presets, res.Groups, res.GroupChats, res.Settings, res.Secrets)
	return 0
}

func formatCandidateSummary(c compat.SillyTavernCandidate) string {
	var parts []string
	if c.Characters > 0 {
		parts = append(parts, fmt.Sprintf("%d chars", c.Characters))
	}
	if c.Chats > 0 {
		parts = append(parts, fmt.Sprintf("%d chats", c.Chats))
	}
	if c.Worlds > 0 {
		parts = append(parts, fmt.Sprintf("%d worlds", c.Worlds))
	}
	if c.Presets > 0 {
		parts = append(parts, fmt.Sprintf("%d presets", c.Presets))
	}
	if c.Groups > 0 {
		parts = append(parts, fmt.Sprintf("%d groups", c.Groups))
	}
	if c.HasSettings {
		parts = append(parts, "settings")
	}
	if c.HasSecrets {
		parts = append(parts, "secrets")
	}
	if len(parts) == 0 {
		return c.UserHandle
	}
	return strings.Join(parts, ", ")
}
