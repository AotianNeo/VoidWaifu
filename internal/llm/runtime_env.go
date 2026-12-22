package llm

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func isWritableTempDir(dir string, allowCreate bool) bool {
	clean := strings.TrimSpace(dir)
	if clean == "" {
		return false
	}
	if st, err := os.Stat(clean); err != nil {
		if !allowCreate {
			return false
		}
		if mkErr := os.MkdirAll(clean, 0o700); mkErr != nil {
			return false
		}
	} else if !st.IsDir() {
		return false
	}

	probe, err := os.MkdirTemp(clean, ".vw-tmp-probe-*")
	if err != nil {
		return false
	}
	_ = os.RemoveAll(probe)
	return true
}

type tempCandidate struct {
	path        string
	allowCreate bool
}

// ResolveWritableTempDirForEnv inspects env (falling back to process environment) and returns a
// verified writable temporary directory. This heals cross-UID Android/Termux launches (e.g. via
// usb-bridge or root wrappers) where inherited TMPDIR points to another app's private cache dir.
func ResolveWritableTempDirForEnv(env []string) string {
	lookup := func(key string) string {
		if len(env) > 0 {
			return strings.TrimSpace(envLookupValue(env, key))
		}
		return strings.TrimSpace(os.Getenv(key))
	}

	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		if cur := lookup(key); cur != "" && isWritableTempDir(cur, false) {
			return cur
		}
	}

	prefix := lookup("PREFIX")
	xdgCache := lookup("XDG_CACHE_HOME")
	home := lookup("HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}

	var candidates []tempCandidate
	if prefix != "" {
		candidates = append(candidates, tempCandidate{
			path:        filepath.Join(prefix, "tmp"),
			allowCreate: true,
		})
	}
	if runtime.GOOS != "windows" {
		candidates = append(candidates, tempCandidate{
			path:        "/data/data/com.termux/files/usr/tmp",
			allowCreate: false,
		})
	}
	candidates = append(candidates, tempCandidate{
		path:        os.TempDir(),
		allowCreate: false,
	})
	if runtime.GOOS != "windows" {
		candidates = append(candidates, tempCandidate{
			path:        "/tmp",
			allowCreate: false,
		})
	}
	if xdgCache != "" {
		candidates = append(candidates, tempCandidate{
			path:        filepath.Join(xdgCache, "voidwaifu-tmp"),
			allowCreate: true,
		})
	}
	if home != "" {
		candidates = append(candidates, tempCandidate{
			path:        filepath.Join(home, ".cache", "voidwaifu-tmp"),
			allowCreate: true,
		})
	}
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		candidates = append(candidates, tempCandidate{
			path:        filepath.Join(wd, ".voidwaifu-tmp"),
			allowCreate: true,
		})
	}

	seen := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		p := strings.TrimSpace(cand.path)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if isWritableTempDir(p, cand.allowCreate) {
			return p
		}
	}
	return ""
}

// EnsureWritableTempDir repairs the current process TMPDIR (and broken TMP/TEMP variables) if the
// inherited temp directory is missing or unwritable for the current UID.
func EnsureWritableTempDir() string {
	valid := ResolveWritableTempDirForEnv(os.Environ())
	if valid == "" {
		return os.TempDir()
	}
	if cur := strings.TrimSpace(os.Getenv("TMPDIR")); cur == "" || !isWritableTempDir(cur, false) {
		_ = os.Setenv("TMPDIR", valid)
	}
	for _, key := range []string{"TMP", "TEMP"} {
		if cur := strings.TrimSpace(os.Getenv(key)); cur != "" && !isWritableTempDir(cur, false) {
			_ = os.Setenv(key, valid)
		}
	}
	return valid
}

// EnsureRuntimeEnv heals process environment anomalies common in Android/Termux daemon launches:
//  1. Replaces cross-UID unwritable TMPDIR (e.g. /data/user/0/<other-pkg>/cache) with a verified writable temp dir.
//  2. Upgrades SHELL=/system/bin/sh to Termux bash when running inside Termux.
//  3. Appends existing user-level CLI directories (~/.local/bin, ~/.bun/bin, ~/.grok/bin, ~/bin, etc.) to PATH if missing.
func EnsureRuntimeEnv() string {
	validTmp := EnsureWritableTempDir()
	if runtime.GOOS == "windows" {
		return validTmp
	}

	prefix := strings.TrimSpace(os.Getenv("PREFIX"))
	if prefix == "" {
		if st, err := os.Stat("/data/data/com.termux/files/usr"); err == nil && st.IsDir() {
			prefix = "/data/data/com.termux/files/usr"
		}
	}
	if prefix != "" {
		termuxBash := filepath.Join(prefix, "bin", "bash")
		curShell := strings.TrimSpace(os.Getenv("SHELL"))
		if curShell == "" || curShell == "/system/bin/sh" || curShell == "/bin/sh" {
			if st, err := os.Stat(termuxBash); err == nil && !st.IsDir() {
				_ = os.Setenv("SHELL", termuxBash)
			}
		}
	}

	home := strings.TrimSpace(os.Getenv("HOME"))
	var extraDirs []string
	if prefix != "" {
		extraDirs = append(extraDirs, filepath.Join(prefix, "bin"))
	}
	if home != "" {
		extraDirs = append(extraDirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".grok", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, "bin"),
			filepath.Join(home, "go", "bin"),
		)
	}

	curPath := os.Getenv("PATH")
	existing := make(map[string]bool)
	var parts []string
	for _, seg := range filepath.SplitList(curPath) {
		if seg != "" {
			existing[seg] = true
			parts = append(parts, seg)
		}
	}
	changed := false
	for _, dir := range extraDirs {
		if existing[dir] {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			existing[dir] = true
			parts = append(parts, dir)
			changed = true
		}
	}
	if changed {
		_ = os.Setenv("PATH", strings.Join(parts, string(os.PathListSeparator)))
	}
	return validTmp
}
