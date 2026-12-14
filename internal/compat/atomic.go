package compat

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var invalidFilenameChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

// WriteFileAtomic writes data to a temporary sibling file and renames it atomically into place.
func WriteFileAtomic(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".vw-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// IsPathUnderParent verifies that childPath is strictly contained inside parentDir (no traversal).
func IsPathUnderParent(parentDir, childPath string) bool {
	absParent, err := filepath.Abs(parentDir)
	if err != nil {
		return false
	}
	absChild, err := filepath.Abs(childPath)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absParent, absChild)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// SanitizeFilename strips unsafe path characters matching SillyTavern's sanitize-filename behavior.
func SanitizeFilename(name string) string {
	s := strings.TrimSpace(name)
	s = invalidFilenameChars.ReplaceAllString(s, "")
	s = strings.TrimRight(s, ". ")
	if s == "" || s == "." || s == ".." {
		return "untitled"
	}
	return s
}

// HumanizedDateTime returns a SillyTavern-compatible chat timestamp filename prefix like "2026-12-14@18h40m00s".
func HumanizedDateTime(t time.Time) string {
	return fmt.Sprintf("%04d-%02d-%02d@%02dh%02dm%02ds",
		t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second())
}

// RandomHex generates n random bytes encoded as lowercase hex.
func RandomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
