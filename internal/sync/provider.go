package sync

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// ErrNotFound is returned by RemoteBackend.Get when the requested object does not exist.
var ErrNotFound = errors.New("sync: remote object not found")

// RemoteObject describes an encrypted object stored in a remote backend.
type RemoteObject struct {
	Key     string    `json:"key"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	ETag    string    `json:"etag,omitempty"`
}

// RemoteBackend abstracts zero-knowledge blob storage across Google Drive,
// Google Cloud Storage, and local mirror directories.
type RemoteBackend interface {
	Name() string
	Put(ctx context.Context, key string, data []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]RemoteObject, error)
	CheckHealth(ctx context.Context) error
}

// normalizeRemoteKey validates and canonicalizes a logical remote object key.
// Keys must use forward slashes, contain no path traversal segments, and be non-empty.
func normalizeRemoteKey(key string) (string, error) {
	if key == "" {
		return "", errors.New("sync: empty remote key")
	}
	if strings.ContainsRune(key, '\x00') || strings.ContainsRune(key, '\\') {
		return "", fmt.Errorf("sync: invalid characters in remote key %q", key)
	}
	if strings.HasPrefix(key, "/") {
		return "", fmt.Errorf("sync: remote key must be relative: %q", key)
	}
	cleaned := path.Clean(key)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("sync: unsafe remote key %q", key)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("sync: unsafe segment in remote key %q", key)
		}
	}
	return cleaned, nil
}

// normalizePrefix validates an optional listing prefix.
func normalizePrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	if strings.ContainsRune(prefix, '\x00') || strings.ContainsRune(prefix, '\\') {
		return "", fmt.Errorf("sync: invalid characters in prefix %q", prefix)
	}
	if strings.HasPrefix(prefix, "/") {
		return "", fmt.Errorf("sync: prefix must be relative: %q", prefix)
	}
	for _, seg := range strings.Split(prefix, "/") {
		if seg == ".." {
			return "", fmt.Errorf("sync: unsafe prefix %q", prefix)
		}
	}
	return prefix, nil
}
