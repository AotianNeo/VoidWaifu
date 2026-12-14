package config

import (
	"os/exec"
	"runtime"
	"strings"
	"sync"
)

// AppName is the canonical brand name of this application.
const AppName = "VoidWaifu"

// AppVersion is the semantic version of VoidWaifu.
const AppVersion = "2.0.0"

// VersionInfo describes the running VoidWaifu build and git metadata.
type VersionInfo struct {
	Name        string `json:"name"`
	Version     string `json:"pkgVersion"`
	Agent       string `json:"agent"`
	GitBranch   string `json:"gitBranch"`
	GitRevision string `json:"gitRevision"`
	CommitDate  string `json:"commitDate"`
	IsLatest    bool   `json:"isLatest"`
	GoVersion   string `json:"goVersion"`
	Platform    string `json:"platform"`
}

var (
	versionOnce   sync.Once
	cachedVersion VersionInfo
)

// GetVersion returns cached build and git repository version metadata.
func GetVersion() VersionInfo {
	versionOnce.Do(func() {
		var branch, rev, commitDate string
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			branch = runGit("rev-parse", "--abbrev-ref", "HEAD")
		}()
		go func() {
			defer wg.Done()
			rev = runGit("rev-parse", "--short", "HEAD")
		}()
		go func() {
			defer wg.Done()
			commitDate = runGit("log", "-1", "--format=%cI")
		}()
		wg.Wait()

		cachedVersion = VersionInfo{
			Name:        AppName,
			Version:     AppVersion,
			Agent:       AppName + ":" + AppVersion,
			GitBranch:   branch,
			GitRevision: rev,
			CommitDate:  commitDate,
			IsLatest:    true,
			GoVersion:   runtime.Version(),
			Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		}
	})
	return cachedVersion
}

func runGit(args ...string) string {
	cmd := exec.Command("git", args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
