// Package stplugins manages SillyTavern browser extensions and server plugins.
package stplugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"voidwaifu/internal/compat"
)

var (
	ErrAlreadyExists   = errors.New("extension already exists")
	ErrNotFound        = errors.New("extension or branch not found")
	ErrInvalidName     = errors.New("invalid extension or branch name")
	ErrInvalidURL      = errors.New("invalid repository URL")
	ErrInvalidManifest = errors.New("invalid extension manifest")
	ErrForbiddenPath   = errors.New("forbidden extension path")
)

type DiscoveredExtension struct {
	Type     string         `json:"type"`
	Name     string         `json:"name"`
	Folder   string         `json:"-"`
	Path     string         `json:"-"`
	Manifest map[string]any `json:"manifest"`
}
type ExtensionInfo struct {
	Type      string         `json:"type"`
	Name      string         `json:"name"`
	Folder    string         `json:"folder"`
	Manifest  map[string]any `json:"manifest"`
	IsGit     bool           `json:"is_git"`
	Branch    string         `json:"branch"`
	Commit    string         `json:"commit"`
	RemoteURL string         `json:"remote_url"`
	Path      string         `json:"path"`
}
type InstallResult struct {
	Version       string `json:"version"`
	Author        string `json:"author"`
	DisplayName   string `json:"display_name"`
	ExtensionPath string `json:"extensionPath"`
	FolderName    string `json:"folderName"`
}
type VersionInfo struct {
	CurrentBranchName string `json:"currentBranchName"`
	CurrentCommitHash string `json:"currentCommitHash"`
	IsUpToDate        bool   `json:"isUpToDate"`
	RemoteUrl         string `json:"remoteUrl"`
}
type UpdateResult struct {
	ShortCommitHash string `json:"shortCommitHash"`
	ExtensionPath   string `json:"extensionPath"`
	IsUpToDate      bool   `json:"isUpToDate"`
	RemoteUrl       string `json:"remoteUrl"`
}
type BranchInfo struct {
	Current bool   `json:"current"`
	Commit  string `json:"commit"`
	Name    string `json:"name"`
	Label   string `json:"label"`
}

type ExtensionManager struct {
	local, global string
	AllowFileURLs bool
	mu            sync.Mutex
}

func NewExtensionManager(local, global string) *ExtensionManager {
	return &ExtensionManager{local: local, global: global}
}

func (m *ExtensionManager) root(global bool) string {
	if global {
		return m.global
	}
	return m.local
}

func validFolder(name string) bool {
	return name != "" && !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, ".") && !strings.Contains(name, "..") && compat.SanitizeFilename(name) == name
}

func (m *ExtensionManager) location(name string, global, create bool) (string, error) {
	folder := strings.TrimPrefix(name, "third-party/")
	if !validFolder(folder) {
		return "", ErrInvalidName
	}
	root := m.root(global)
	path := filepath.Join(root, folder)
	if root == "" || !compat.IsPathUnderParent(root, path) {
		return "", ErrForbiddenPath
	}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if create {
			return path, nil
		}
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if create {
		return "", ErrAlreadyExists
	}
	if !st.IsDir() {
		return "", ErrForbiddenPath
	}
	return path, nil
}

func manifest(dir string) (map[string]any, error) {
	file := filepath.Join(dir, "manifest.json")
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() {
		return nil, ErrInvalidManifest
	}
	data, err := os.ReadFile(file)
	var obj map[string]any
	if err != nil || json.Unmarshal(data, &obj) != nil || obj == nil {
		return nil, ErrInvalidManifest
	}
	return obj, nil
}

func (m *ExtensionManager) Discover() ([]DiscoveredExtension, error) {
	result := []DiscoveredExtension{}
	seen := map[string]bool{}
	for i, root := range []string{m.local, m.global} {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || !validFolder(name) || seen[name] {
				continue
			}
			dir := filepath.Join(root, name)
			obj, err := manifest(dir)
			if err != nil {
				continue
			}
			seen[name] = true
			kind := "local"
			if i == 1 {
				kind = "global"
			}
			result = append(result, DiscoveredExtension{kind, "third-party/" + name, name, dir, obj})
		}
	}
	return result, nil
}

func (m *ExtensionManager) ListDetailed() ([]ExtensionInfo, error) {
	items, err := m.Discover()
	if err != nil {
		return nil, err
	}
	out := make([]ExtensionInfo, 0, len(items))
	for _, e := range items {
		info := ExtensionInfo{Type: e.Type, Name: e.Name, Folder: e.Folder, Path: e.Path, Manifest: e.Manifest}
		if isRepo(e.Path) {
			v, err := localVersion(context.Background(), e.Path)
			if err == nil {
				info.IsGit = true
				info.Branch = v.CurrentBranchName
				info.Commit = v.CurrentCommitHash
				info.RemoteURL = v.RemoteUrl
			}
		}
		out = append(out, info)
	}
	return out, nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	// Never let a broken extension repository fall back to the app repository.
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs))
	}
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if e, ok := err.(*exec.ExitError); ok {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(e.Stderr)))
	}
	return strings.TrimSpace(string(data)), err
}

func isRepo(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil && st.IsDir()
}

func (m *ExtensionManager) Install(ctx context.Context, rawURL, branch string, global bool) (*InstallResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || strings.ContainsAny(rawURL, "\x00\r\n\\") {
		return nil, ErrInvalidURL
	}
	webURL := (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
	fileURL := m.AllowFileURLs && u.Scheme == "file" && u.Host == "" && filepath.IsAbs(u.Path)
	if !webURL && !fileURL {
		return nil, ErrInvalidURL
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	folder, err := url.PathUnescape(path[strings.LastIndex(path, "/")+1:])
	folder = strings.TrimSuffix(folder, ".git")
	if err != nil || !validFolder(folder) {
		return nil, ErrInvalidName
	}
	dst, err := m.location(folder, global, true)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(dst)
	if err = os.MkdirAll(root, 0755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(root, ".install-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	args := []string{"clone", "--depth=1"}
	if branch != "" {
		if strings.HasPrefix(branch, "-") {
			return nil, ErrInvalidName
		}
		args = append(args, "--branch", branch)
	}
	if _, err = git(ctx, "", append(args, "--", rawURL, tmp)...); err != nil {
		return nil, err
	}
	obj, err := manifest(tmp)
	if err != nil {
		return nil, err
	}
	if err = os.Rename(tmp, dst); err != nil {
		return nil, err
	}
	field := func(k string) string {
		if obj[k] == nil {
			return ""
		}
		return fmt.Sprint(obj[k])
	}
	return &InstallResult{field("version"), field("author"), field("display_name"), dst, folder}, nil
}

func localVersion(ctx context.Context, dir string) (*VersionInfo, error) {
	v := &VersionInfo{IsUpToDate: true}
	if !isRepo(dir) {
		return v, nil
	}
	var err error
	v.CurrentCommitHash, err = git(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, err
	}
	v.CurrentBranchName, err = git(ctx, dir, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	v.RemoteUrl, _ = git(ctx, dir, "remote", "get-url", "origin")
	return v, nil
}

func remoteVersion(ctx context.Context, dir string) (*VersionInfo, error) {
	v, err := localVersion(ctx, dir)
	if err != nil || v.RemoteUrl == "" || v.CurrentBranchName == "" {
		return v, err
	}
	if _, err = git(ctx, dir, "fetch", "origin"); err != nil {
		return nil, err
	}
	count, err := git(ctx, dir, "rev-list", "--count", "HEAD..refs/remotes/origin/"+v.CurrentBranchName)
	if err != nil {
		return nil, err
	}
	v.IsUpToDate = count == "0"
	return v, nil
}

func (m *ExtensionManager) Version(ctx context.Context, name string, global bool) (*VersionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, err := m.location(name, global, false)
	if err != nil {
		return nil, err
	}
	return remoteVersion(ctx, dir)
}

func (m *ExtensionManager) Update(ctx context.Context, name string, global bool) (*UpdateResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, err := m.location(name, global, false)
	if err != nil {
		return nil, err
	}
	v, err := remoteVersion(ctx, dir)
	if err != nil {
		return nil, err
	}
	if v.CurrentBranchName == "" || v.RemoteUrl == "" {
		return nil, errors.New("extension requires a Git branch with origin")
	}
	hash := v.CurrentCommitHash
	// SillyTavern reports whether the extension was current before pulling.
	if !v.IsUpToDate {
		if _, err = git(ctx, dir, "pull", "--ff-only", "--", "origin", v.CurrentBranchName); err != nil {
			return nil, err
		}
		hash, err = git(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
	}
	if len(hash) < 7 {
		return nil, errors.New("invalid Git commit")
	}
	return &UpdateResult{hash[:7], dir, v.IsUpToDate, v.RemoteUrl}, nil
}

func (m *ExtensionManager) Branches(ctx context.Context, name string, global bool) ([]BranchInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, err := m.location(name, global, false)
	if err != nil {
		return nil, err
	}
	if !isRepo(dir) {
		return nil, ErrNotFound
	}
	shallow, err := git(ctx, dir, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	if _, err = git(ctx, dir, "remote", "set-branches", "origin", "*"); err != nil {
		return nil, err
	}
	args := []string{"fetch", "--prune"}
	if shallow == "true" {
		args = append(args, "--unshallow")
	}
	if _, err = git(ctx, dir, append(args, "origin")...); err != nil {
		return nil, err
	}
	raw, err := git(ctx, dir, "for-each-ref", "--format=%(refname:strip=2)%00%(HEAD)%00%(objectname:short)%00%(subject)%00%(symref)", "refs/heads", "refs/remotes/origin")
	if err != nil {
		return nil, err
	}
	out := []BranchInfo{}
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Split(line, "\x00")
		if len(f) == 5 && f[4] == "" {
			out = append(out, BranchInfo{f[1] == "*", f[2], f[0], f[3]})
		}
	}
	return out, nil
}

func (m *ExtensionManager) SwitchBranch(ctx context.Context, name, branch string, global bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, err := m.location(name, global, false)
	if err != nil {
		return err
	}
	if !isRepo(dir) {
		return ErrNotFound
	}
	local, remote := strings.CutPrefix(branch, "origin/")
	if strings.HasPrefix(local, "-") || local == "HEAD" {
		return ErrInvalidName
	}
	if _, err = git(ctx, dir, "check-ref-format", "refs/heads/"+local); err != nil {
		return ErrInvalidName
	}
	exists := func(ref string) bool {
		_, err := git(ctx, dir, "show-ref", "--verify", "--quiet", ref)
		return err == nil
	}
	if exists("refs/heads/" + local) {
		_, err = git(ctx, dir, "checkout", local, "--")
	} else if remote && exists("refs/remotes/"+branch) {
		_, err = git(ctx, dir, "checkout", "-b", local, "refs/remotes/"+branch)
	} else {
		return ErrNotFound
	}
	return err
}

func (m *ExtensionManager) Move(name, source, destination string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !((source == "local" && destination == "global") || (source == "global" && destination == "local")) {
		return ErrInvalidName
	}
	src, err := m.location(name, source == "global", false)
	if err != nil {
		return err
	}
	dst, err := m.location(name, destination == "global", true)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func (m *ExtensionManager) Delete(name string, global bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, err := m.location(name, global, false)
	if err != nil {
		return "", err
	}
	return dir, os.RemoveAll(dir)
}

func (m *ExtensionManager) ResolveAssetPath(folder, rel string) (string, error) {
	if !validFolder(folder) || !fs.ValidPath(rel) || rel == "." || strings.ContainsAny(rel, "\\:\x00") {
		return "", ErrForbiddenPath
	}
	dir, err := m.location(folder, false, false)
	if errors.Is(err, ErrNotFound) {
		dir, err = m.location(folder, true, false)
	}
	if err != nil {
		return "", err
	}
	// Reject links component by component, including aliases into .git.
	path := dir
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if strings.EqualFold(strings.TrimRight(part, " ."), ".git") {
			return "", ErrForbiddenPath
		}
		path = filepath.Join(path, part)
		st, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return "", ErrNotFound
		}
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return "", ErrForbiddenPath
		}
		if i == len(parts)-1 && !st.Mode().IsRegular() {
			return "", ErrForbiddenPath
		}
	}
	return path, nil
}
