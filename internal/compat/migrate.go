package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const migrationStateFileName = ".voidwaifu-migration.json"

// SillyTavernCandidate describes a detected local SillyTavern installation containing user data.
type SillyTavernCandidate struct {
	RootPath    string `json:"root_path"`             // Absolute path to the SillyTavern user data directory
	InstallDir  string `json:"install_dir,omitempty"` // Parent SillyTavern installation directory if identifiable
	UserHandle  string `json:"user_handle"`           // Detected user handle (e.g. "default-user" or "legacy-public")
	Layout      string `json:"layout"`                // "v1.12+" or "legacy-public"
	Characters  int    `json:"characters"`
	Chats       int    `json:"chats"`
	Extensions  int    `json:"extensions"`
	Worlds      int    `json:"worlds"`
	Presets     int    `json:"presets"`
	Groups      int    `json:"groups"`
	HasSettings bool   `json:"has_settings"`
	HasSecrets  bool   `json:"has_secrets"`
}

// TotalItems returns the total count of migratable resource files discovered in the candidate.
func (c SillyTavernCandidate) TotalItems() int {
	n := c.Characters + c.Chats + c.Worlds + c.Presets + c.Groups + c.Extensions
	if c.HasSettings {
		n++
	}
	if c.HasSecrets {
		n++
	}
	return n
}

// ImportOptions configures a safe non-destructive SillyTavern data import.
type ImportOptions struct {
	IncludeSecrets bool `json:"include_secrets"`
	Overwrite      bool `json:"overwrite"`
}

// ImportResult summarizes files copied from a SillyTavern installation into VoidWaifu.
type ImportResult struct {
	SourcePath  string `json:"source_path"`
	TargetPath  string `json:"target_path"`
	Characters  int    `json:"characters"`
	Chats       int    `json:"chats"`
	Extensions  int    `json:"extensions"`
	Worlds      int    `json:"worlds"`
	Presets     int    `json:"presets"`
	Groups      int    `json:"groups"`
	GroupChats  int    `json:"group_chats"`
	Settings    bool   `json:"settings"`
	Secrets     bool   `json:"secrets"`
	Skipped     int    `json:"skipped"`
	TotalCopied int    `json:"total_copied"`
	DurationMs  int64  `json:"duration_ms"`
}

// MigrationState is persisted inside <dataRoot>/.voidwaifu-migration.json so startup
// prompts are never repeated after the user imports or dismisses them.
type MigrationState struct {
	Completed   bool          `json:"completed"`
	Dismissed   bool          `json:"dismissed"`
	SourcePath  string        `json:"source_path,omitempty"`
	UpdatedAt   string        `json:"updated_at"`
	LastSummary *ImportResult `json:"last_summary,omitempty"`
}

// MigrationPromptDisabled reports whether startup SillyTavern import prompts are disabled via env.
func MigrationPromptDisabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("VOIDWAIFU_NO_IMPORT_PROMPT")))
	return v == "1" || v == "true" || v == "yes"
}

// ReadMigrationState reads <dataRoot>/.voidwaifu-migration.json if present.
func ReadMigrationState(dataRoot string) (*MigrationState, error) {
	if strings.TrimSpace(dataRoot) == "" {
		return nil, os.ErrNotExist
	}
	p := filepath.Join(dataRoot, migrationStateFileName)
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var st MigrationState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// SaveMigrationState atomically writes <dataRoot>/.voidwaifu-migration.json.
func SaveMigrationState(dataRoot string, st MigrationState) error {
	if strings.TrimSpace(dataRoot) == "" {
		return errors.New("data root is required")
	}
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		return err
	}
	if st.UpdatedAt == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(dataRoot, migrationStateFileName), raw, 0o600)
}

// DismissMigration marks the startup migration prompt as dismissed so it will not show again.
func DismissMigration(dataRoot string) error {
	return SaveMigrationState(dataRoot, MigrationState{
		Dismissed: true,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

// ShouldPromptMigration reports whether VoidWaifu should offer to import SillyTavern data:
// true only when prompts are not disabled, the user has neither imported nor dismissed yet,
// and the target VoidWaifu data root has no existing user chats yet (fresh installation).
func ShouldPromptMigration(dataRoot, handle string) bool {
	if MigrationPromptDisabled() || strings.TrimSpace(dataRoot) == "" {
		return false
	}
	if st, err := ReadMigrationState(dataRoot); err == nil && st != nil {
		if st.Completed || st.Dismissed {
			return false
		}
	}
	if strings.TrimSpace(handle) == "" {
		handle = DefaultUserHandle
	}
	userRoot := filepath.Join(dataRoot, SanitizeFilename(handle))
	// If user already has saved chats or rooms in VoidWaifu, consider it an established install.
	if countNestedFiles(filepath.Join(userRoot, "chats"), ".jsonl") > 0 {
		return false
	}
	if countDirFiles(filepath.Join(userRoot, "groups"), ".json") > 0 {
		return false
	}
	return true
}

// ScanSillyTavernDirs searches standard local paths (plus optional extraPaths and
// SILLYTAVERN_DIR / VOIDWAIFU_MIGRATE_FROM env vars) for existing SillyTavern user data,
// deduplicating symlinks and strictly excluding currentDataRoot itself.
func ScanSillyTavernDirs(currentDataRoot string, extraPaths ...string) []SillyTavernCandidate {
	excludeRoot := canonicalPath(currentDataRoot)
	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()

	var probeBases []string
	addBase := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, p[2:])
		}
		probeBases = append(probeBases, p)
	}

	// 1. Explicit env overrides & caller-supplied extra paths first
	for _, envKey := range []string{"VOIDWAIFU_MIGRATE_FROM", "SILLYTAVERN_DIR", "SILLYTAVERN_DATA_ROOT"} {
		addBase(os.Getenv(envKey))
	}
	for _, ep := range extraPaths {
		addBase(ep)
	}

	// 2. Sibling directories relative to current working directory
	if cwd != "" {
		parent := filepath.Dir(cwd)
		for _, name := range []string{"SillyTavern", "sillytavern", "SillyTavern-Staging", "SillyTavern-release"} {
			addBase(filepath.Join(parent, name))
			addBase(filepath.Join(cwd, name))
		}
	}

	// 3. Common installation directories under $HOME and system roots
	if home != "" {
		for _, rel := range []string{
			"SillyTavern",
			"sillytavern",
			"Documents/SillyTavern",
			"Desktop/SillyTavern",
			"Projects/SillyTavern",
			"Code/SillyTavern",
			"dev/SillyTavern",
			"workspace/SillyTavern",
			"Apps/SillyTavern",
			"Library/Application Support/SillyTavern",
			".local/share/SillyTavern",
			"storage/shared/SillyTavern",
		} {
			addBase(filepath.Join(home, rel))
		}
	}
	addBase("/opt/SillyTavern")
	addBase("/srv/SillyTavern")

	seen := make(map[string]struct{})
	var seenInfos []os.FileInfo
	var candidates []SillyTavernCandidate

	inspectAndAdd := func(userDir, installDir, handle, layout string) {
		canon := canonicalPath(userDir)
		if canon == "" {
			return
		}
		if excludeRoot != "" && (canon == excludeRoot || IsPathUnderParent(excludeRoot, canon)) {
			return
		}
		if _, dup := seen[canon]; dup {
			return
		}
		fi, statErr := os.Stat(canon)
		if statErr != nil || !fi.IsDir() {
			return
		}
		for _, prev := range seenInfos {
			if os.SameFile(prev, fi) {
				return
			}
		}
		seen[canon] = struct{}{}
		seenInfos = append(seenInfos, fi)

		cand, ok := inspectUserDataDir(canon, canonicalPath(installDir), handle, layout)
		if ok {
			candidates = append(candidates, cand)
		}
	}

	for _, base := range probeBases {
		info, err := os.Stat(base)
		if err != nil || !info.IsDir() {
			continue
		}

		// Case A: base is directly a SillyTavern user directory (contains characters/ + settings.json etc.)
		if looksLikeUserDataDir(base) {
			handle := filepath.Base(base)
			if handle == "public" {
				inspectAndAdd(base, filepath.Dir(base), "legacy-public", "legacy-public")
			} else {
				inspectAndAdd(base, filepath.Dir(filepath.Dir(base)), handle, "v1.12+")
			}
			continue
		}

		// Case B: base is a SillyTavern `data/` directory containing user handles (e.g. default-user/)
		dataDir := base
		installDir := filepath.Dir(base)
		if sub := filepath.Join(base, "data"); isDir(sub) {
			dataDir = sub
			installDir = base
		}
		if entries, readErr := os.ReadDir(dataDir); readErr == nil {
			for _, ent := range entries {
				if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || strings.HasPrefix(ent.Name(), "_") {
					continue
				}
				uDir := filepath.Join(dataDir, ent.Name())
				if looksLikeUserDataDir(uDir) {
					inspectAndAdd(uDir, installDir, ent.Name(), "v1.12+")
				}
			}
		}

		// Case C: legacy pre-1.12 SillyTavern `public/` flat layout
		pubDir := filepath.Join(base, "public")
		if isDir(pubDir) && looksLikeUserDataDir(pubDir) {
			inspectAndAdd(pubDir, base, "legacy-public", "legacy-public")
		}
	}

	explicitPref := canonicalPath(os.Getenv("VOIDWAIFU_MIGRATE_FROM"))
	if explicitPref == "" {
		explicitPref = canonicalPath(os.Getenv("SILLYTAVERN_DIR"))
	}
	if explicitPref == "" {
		explicitPref = canonicalPath(os.Getenv("SILLYTAVERN_DATA_ROOT"))
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if explicitPref != "" {
			iPref := candidates[i].RootPath == explicitPref || IsPathUnderParent(explicitPref, candidates[i].RootPath)
			jPref := candidates[j].RootPath == explicitPref || IsPathUnderParent(explicitPref, candidates[j].RootPath)
			if iPref != jPref {
				return iPref
			}
		}
		// Prioritize candidates with the richest real user data (chats + characters + worlds + presets)
		scoreI := candidates[i].Chats*3 + candidates[i].Characters*2 + candidates[i].Worlds + candidates[i].Presets + candidates[i].Groups + candidates[i].Extensions
		scoreJ := candidates[j].Chats*3 + candidates[j].Characters*2 + candidates[j].Worlds + candidates[j].Presets + candidates[j].Groups + candidates[j].Extensions
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		return candidates[i].RootPath < candidates[j].RootPath
	})

	return candidates
}

// InspectSillyTavernPath resolves a user-supplied path (which may point to a SillyTavern repo root,
// its data/ folder, or a specific user directory like data/default-user) and returns its candidate metadata.
func InspectSillyTavernPath(rawPath string) (*SillyTavernCandidate, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return nil, errors.New("source path is required")
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, fmt.Errorf("invalid source path: %w", err)
	}
	if !isDir(abs) {
		return nil, fmt.Errorf("SillyTavern directory does not exist: %s", abs)
	}

	if looksLikeUserDataDir(abs) {
		handle := filepath.Base(abs)
		layout := "v1.12+"
		installDir := filepath.Dir(filepath.Dir(abs))
		if handle == "public" {
			handle = "legacy-public"
			layout = "legacy-public"
			installDir = filepath.Dir(abs)
		}
		if c, ok := inspectUserDataDir(abs, installDir, handle, layout); ok {
			return &c, nil
		}
	}

	// Check <abs>/data/default-user or first user dir inside <abs>/data or <abs>
	for _, candidateDataDir := range []string{filepath.Join(abs, "data"), abs} {
		defUser := filepath.Join(candidateDataDir, DefaultUserHandle)
		if looksLikeUserDataDir(defUser) {
			if c, ok := inspectUserDataDir(defUser, abs, DefaultUserHandle, "v1.12+"); ok {
				return &c, nil
			}
		}
		if entries, err := os.ReadDir(candidateDataDir); err == nil {
			for _, ent := range entries {
				if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || strings.HasPrefix(ent.Name(), "_") {
					continue
				}
				uDir := filepath.Join(candidateDataDir, ent.Name())
				if looksLikeUserDataDir(uDir) {
					if c, ok := inspectUserDataDir(uDir, abs, ent.Name(), "v1.12+"); ok {
						return &c, nil
					}
				}
			}
		}
	}

	if pub := filepath.Join(abs, "public"); looksLikeUserDataDir(pub) {
		if c, ok := inspectUserDataDir(pub, abs, "legacy-public", "legacy-public"); ok {
			return &c, nil
		}
	}

	return nil, fmt.Errorf("no SillyTavern user data found in %s", abs)
}

// ImportSillyTavernData performs a safe, non-destructive copy of characters, chats, World Info,
// OpenAI/textgen/instruct/context/sysprompt/reasoning presets, groups/group chats, settings.json,
// and optionally secrets.json (mode 0600) from a SillyTavern directory into VoidWaifu's dataRoot.
// The source SillyTavern directory is strictly read-only and never modified.
func ImportSillyTavernData(srcPath, dstDataRoot, targetHandle string, opts ImportOptions) (*ImportResult, error) {
	start := time.Now()
	cand, err := InspectSillyTavernPath(srcPath)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(dstDataRoot) == "" {
		return nil, errors.New("destination data root is required")
	}
	if strings.TrimSpace(targetHandle) == "" {
		targetHandle = DefaultUserHandle
	}

	dstDirs, err := ResolveUserDirectories(dstDataRoot, targetHandle)
	if err != nil {
		return nil, fmt.Errorf("prepare VoidWaifu directories: %w", err)
	}

	srcCanon := canonicalPath(cand.RootPath)
	dstCanon := canonicalPath(dstDirs.Root)
	if srcCanon != "" && dstCanon != "" && srcCanon == dstCanon {
		return nil, errors.New("source and destination directories are identical")
	}

	res := &ImportResult{
		SourcePath: cand.RootPath,
		TargetPath: dstDirs.Root,
	}

	// 1. Characters (*.png)
	n, sk, err := copyMatchingDirFiles(filepath.Join(cand.RootPath, "characters"), dstDirs.Characters, ".png", opts.Overwrite, 0o644)
	if err != nil {
		return nil, fmt.Errorf("import characters: %w", err)
	}
	res.Characters = n
	res.Skipped += sk

	// 2. Chats (<character>/*.jsonl)
	n, sk, err = copyNestedMatchingFiles(filepath.Join(cand.RootPath, "chats"), dstDirs.Chats, ".jsonl", opts.Overwrite, 0o644)
	if err != nil {
		return nil, fmt.Errorf("import chats: %w", err)
	}
	res.Chats = n
	res.Skipped += sk

	// 3. World Info (*.json)
	n, sk, err = copyMatchingDirFiles(filepath.Join(cand.RootPath, "worlds"), dstDirs.Worlds, ".json", opts.Overwrite, 0o644)
	if err != nil {
		return nil, fmt.Errorf("import worlds: %w", err)
	}
	res.Worlds = n
	res.Skipped += sk

	// 4. Presets (OpenAI Settings, TextGen Settings, instruct, context, sysprompt, reasoning)
	presetPairs := [][2]string{
		{"OpenAI Settings", dstDirs.OpenAISettings},
		{"TextGen Settings", dstDirs.TextGenSettings},
		{"instruct", dstDirs.Instruct},
		{"context", dstDirs.Context},
		{"sysprompt", dstDirs.SysPrompts},
		{"reasoning", dstDirs.Reasoning},
	}
	for _, pair := range presetPairs {
		copied, skipped, pErr := copyMatchingDirFiles(filepath.Join(cand.RootPath, pair[0]), pair[1], ".json", opts.Overwrite, 0o644)
		if pErr != nil {
			return nil, fmt.Errorf("import preset dir %q: %w", pair[0], pErr)
		}
		res.Presets += copied
		res.Skipped += skipped
	}

	// 5. Groups (*.json) & Group Chats (*.jsonl)
	n, sk, err = copyMatchingDirFiles(filepath.Join(cand.RootPath, "groups"), dstDirs.Groups, ".json", opts.Overwrite, 0o644)
	if err != nil {
		return nil, fmt.Errorf("import groups: %w", err)
	}
	res.Groups = n
	res.Skipped += sk

	n, sk, err = copyMatchingDirFiles(filepath.Join(cand.RootPath, "group chats"), dstDirs.GroupChats, ".jsonl", opts.Overwrite, 0o644)
	if err != nil {
		return nil, fmt.Errorf("import group chats: %w", err)
	}
	res.GroupChats = n
	res.Skipped += sk

	// 6. settings.json (merge into VoidWaifu's settings.json preserving VoidWaifu defaults if missing)
	srcSettings := filepath.Join(cand.RootPath, "settings.json")
	if fileExists(srcSettings) {
		if err := importSettingsFile(srcSettings, dstDirs.SettingsFile, opts.Overwrite); err != nil {
			return nil, fmt.Errorf("import settings.json: %w", err)
		}
		res.Settings = true
	}

	// 7. secrets.json (opt-in, strictly mode 0600, check both userRoot and parent install root for legacy ST)
	if opts.IncludeSecrets {
		srcSecrets := filepath.Join(cand.RootPath, "secrets.json")
		if !fileExists(srcSecrets) && cand.InstallDir != "" {
			legacySecrets := filepath.Join(cand.InstallDir, "secrets.json")
			if fileExists(legacySecrets) {
				srcSecrets = legacySecrets
			}
		}
		if fileExists(srcSecrets) {
			if opts.Overwrite || !fileExists(dstDirs.SecretsFile) || isEmptyJSONFile(dstDirs.SecretsFile) {
				if err := copyFileAtomic(srcSecrets, dstDirs.SecretsFile, 0o600); err != nil {
					return nil, fmt.Errorf("import secrets.json: %w", err)
				}
				res.Secrets = true
			} else {
				res.Skipped++
			}
		}
	}

	for _, src := range extensionFolders(cand.RootPath) {
		dst := filepath.Join(dstDirs.Extensions, filepath.Base(src))
		if _, err := os.Lstat(dst); err == nil && !opts.Overwrite {
			res.Skipped++
			continue
		}
		if err := copyExtension(src, dst); err != nil {
			return nil, fmt.Errorf("import extension %s: %w", src, err)
		}
		res.Extensions++
	}
	res.TotalCopied = res.Characters + res.Chats + res.Worlds + res.Presets + res.Groups + res.GroupChats + res.Extensions
	if res.Settings {
		res.TotalCopied++
	}
	if res.Secrets {
		res.TotalCopied++
	}
	res.DurationMs = time.Since(start).Milliseconds()

	_ = SaveMigrationState(dstDataRoot, MigrationState{
		Completed:   true,
		SourcePath:  cand.RootPath,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
		LastSummary: res,
	})

	return res, nil
}

func importSettingsFile(srcFile, dstFile string, overwrite bool) error {
	srcRaw, err := os.ReadFile(srcFile)
	if err != nil {
		return err
	}
	var srcMap map[string]any
	if err := json.Unmarshal(srcRaw, &srcMap); err != nil {
		return fmt.Errorf("parse source settings.json: %w", err)
	}
	if srcMap == nil {
		srcMap = map[string]any{}
	}
	if !overwrite && fileExists(dstFile) {
		if dstRaw, err := os.ReadFile(dstFile); err == nil {
			var dstMap map[string]any
			if json.Unmarshal(dstRaw, &dstMap) == nil && dstMap != nil {
				// Preserve VoidWaifu-specific keys (theme, work_dir, sandbox) if already set locally.
				for _, vwKey := range []string{"voidwaifu_theme", "work_dir", "sandbox"} {
					if v, ok := dstMap[vwKey]; ok && v != "" {
						if _, existsInSrc := srcMap[vwKey]; !existsInSrc {
							srcMap[vwKey] = v
						}
					}
				}
			}
		}
	}
	merged, err := json.MarshalIndent(srcMap, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(dstFile, merged, 0o644)
}

func inspectUserDataDir(userDir, installDir, handle, layout string) (SillyTavernCandidate, bool) {
	cand := SillyTavernCandidate{
		RootPath:    userDir,
		InstallDir:  installDir,
		UserHandle:  handle,
		Layout:      layout,
		Characters:  countDirFiles(filepath.Join(userDir, "characters"), ".png"),
		Chats:       countNestedFiles(filepath.Join(userDir, "chats"), ".jsonl"),
		Extensions:  len(localExtensionFolders(userDir)),
		Worlds:      countDirFiles(filepath.Join(userDir, "worlds"), ".json"),
		Presets:     countDirFiles(filepath.Join(userDir, "OpenAI Settings"), ".json"),
		Groups:      countDirFiles(filepath.Join(userDir, "groups"), ".json"),
		HasSettings: fileExists(filepath.Join(userDir, "settings.json")),
		HasSecrets:  fileExists(filepath.Join(userDir, "secrets.json")),
	}
	if cand.TotalItems() == 0 {
		return cand, false
	}
	cand.Extensions = len(extensionFolders(userDir))
	cand.HasSecrets = cand.HasSecrets || (installDir != "" && fileExists(filepath.Join(installDir, "secrets.json")))
	return cand, true
}

func looksLikeUserDataDir(dir string) bool {
	if !isDir(dir) {
		return false
	}
	markers := 0
	for _, sub := range []string{"characters", "chats", "worlds", "OpenAI Settings", "groups"} {
		if isDir(filepath.Join(dir, sub)) {
			markers++
		}
	}
	if fileExists(filepath.Join(dir, "settings.json")) {
		markers++
	}
	return markers >= 2 || (markers > 0 && filepath.Base(filepath.Dir(dir)) == "data") || len(localExtensionFolders(dir)) > 0
}

func copyMatchingDirFiles(srcDir, dstDir, ext string, overwrite bool, perm os.FileMode) (copied int, skipped int, err error) {
	entries, readErr := os.ReadDir(srcDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, 0, nil
		}
		return 0, 0, readErr
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return 0, 0, err
	}
	lowerExt := strings.ToLower(ext)
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if lowerExt != "" && !strings.HasSuffix(strings.ToLower(ent.Name()), lowerExt) {
			continue
		}
		srcPath := filepath.Join(srcDir, ent.Name())
		dstPath := filepath.Join(dstDir, ent.Name())
		if !IsPathUnderParent(srcDir, srcPath) || !IsPathUnderParent(dstDir, dstPath) {
			continue
		}
		if !overwrite && fileExists(dstPath) {
			skipped++
			continue
		}
		if err := copyFileAtomic(srcPath, dstPath, perm); err != nil {
			return copied, skipped, err
		}
		copied++
	}
	return copied, skipped, nil
}

func copyNestedMatchingFiles(srcRoot, dstRoot, ext string, overwrite bool, perm os.FileMode) (copied int, skipped int, err error) {
	subEntries, readErr := os.ReadDir(srcRoot)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, 0, nil
		}
		return 0, 0, readErr
	}
	for _, ent := range subEntries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		sDir := filepath.Join(srcRoot, ent.Name())
		dDir := filepath.Join(dstRoot, ent.Name())
		if !IsPathUnderParent(srcRoot, sDir) || !IsPathUnderParent(dstRoot, dDir) {
			continue
		}
		c, sk, cErr := copyMatchingDirFiles(sDir, dDir, ext, overwrite, perm)
		if cErr != nil {
			return copied, skipped, cErr
		}
		copied += c
		skipped += sk
	}
	return copied, skipped, nil
}

func copyFileAtomic(srcPath, dstPath string, perm os.FileMode) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return WriteFileAtomic(dstPath, data, perm)
}

func countDirFiles(dir, ext string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	lowerExt := strings.ToLower(ext)
	count := 0
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if lowerExt == "" || strings.HasSuffix(strings.ToLower(ent.Name()), lowerExt) {
			count++
		}
	}
	return count
}

func countNestedFiles(rootDir, ext string) int {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return 0
	}
	total := 0
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		total += countDirFiles(filepath.Join(rootDir, ent.Name()), ext)
	}
	return total
}

func canonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func isEmptyJSONFile(p string) bool {
	raw, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	t := strings.TrimSpace(string(raw))
	return t == "" || t == "{}" || t == "null"
}

func localExtensionFolders(user string) []string {
	root := filepath.Join(user, "extensions")
	if st, err := os.Lstat(root); err != nil || !st.IsDir() {
		return nil
	}
	return mergeExtensions(extensionChildren(root), extensionChildren(filepath.Join(root, "third-party")))
}

func globalExtensionFolders(user string) []string {
	data := filepath.Dir(user)
	root := filepath.Dir(data)
	if filepath.Base(user) == "public" && filepath.Base(data) != "data" {
		root = data
	} else if filepath.Base(data) != "data" {
		return nil
	}
	global := filepath.Join(root, "public", "scripts", "extensions", "third-party")
	if !IsPathUnderParent(canonicalPath(root), canonicalPath(global)) {
		return nil
	}
	return extensionChildren(global)
}

func extensionFolders(user string) []string {
	return mergeExtensions(localExtensionFolders(user), globalExtensionFolders(user))
}

func mergeExtensions(local, shared []string) []string {
	seen := make(map[string]bool)
	for _, dir := range local {
		seen[filepath.Base(dir)] = true
	}
	for _, dir := range shared {
		if !seen[filepath.Base(dir)] {
			local = append(local, dir)
		}
	}
	return local
}

func extensionChildren(root string) []string {
	if st, err := os.Lstat(root); err != nil || !st.IsDir() {
		return nil
	}
	entries, _ := os.ReadDir(root)
	var folders []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if st, err := os.Lstat(filepath.Join(dir, "manifest.json")); err == nil && st.Mode().IsRegular() {
			folders = append(folders, dir)
		}
	}
	return folders
}

func copyExtension(src, dst string) error {
	parent := filepath.Dir(dst)
	st, err := os.Lstat(parent)
	if err != nil {
		return err
	}
	if !st.IsDir() || IsPathUnderParent(canonicalPath(src), canonicalPath(parent)) {
		return errors.New("unsafe extension destination")
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if err := os.Mkdir(target, 0755); err != nil {
				if info, e := os.Lstat(target); e != nil || !info.IsDir() {
					return err
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFileAtomic(path, target, info.Mode().Perm())
	})
}
