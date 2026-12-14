package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"voidwaifu/internal/compat"
)

// LocalConfig configures a local directory mirror backend (e.g. NAS, iCloud Drive, Syncthing, or tests).
type LocalConfig struct {
	RootDir string `json:"root_dir"`
}

// LocalBackend stores encrypted vault blobs inside a validated local directory.
type LocalBackend struct {
	rootDir string
}

// NewLocalBackend constructs a LocalBackend rooted at cfg.RootDir.
func NewLocalBackend(cfg LocalConfig) (*LocalBackend, error) {
	if strings.TrimSpace(cfg.RootDir) == "" {
		return nil, errors.New("sync/local: root_dir is required")
	}
	absRoot, err := filepath.Abs(cfg.RootDir)
	if err != nil {
		return nil, fmt.Errorf("sync/local: resolve root_dir: %w", err)
	}
	return &LocalBackend{rootDir: absRoot}, nil
}

// Name returns the backend identifier.
func (b *LocalBackend) Name() string {
	return "local"
}

func (b *LocalBackend) resolveKey(key string) (string, error) {
	norm, err := normalizeRemoteKey(key)
	if err != nil {
		return "", err
	}
	fullPath := filepath.Join(b.rootDir, filepath.FromSlash(norm))
	if !compat.IsPathUnderParent(b.rootDir, fullPath) {
		return "", fmt.Errorf("sync/local: path traversal blocked for key %q", key)
	}
	return fullPath, nil
}

// Put writes data atomically to the resolved path under RootDir.
func (b *LocalBackend) Put(ctx context.Context, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := b.resolveKey(key)
	if err != nil {
		return err
	}
	if err := compat.WriteFileAtomic(fullPath, data, 0o600); err != nil {
		return fmt.Errorf("sync/local: write %q: %w", key, err)
	}
	return nil
}

// Get reads the encrypted blob for key or returns ErrNotFound.
func (b *LocalBackend) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fullPath, err := b.resolveKey(key)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sync/local: read %q: %w", key, err)
	}
	return data, nil
}

// Delete removes the blob for key. Deleting a nonexistent key succeeds idempotently.
func (b *LocalBackend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fullPath, err := b.resolveKey(key)
	if err != nil {
		return err
	}
	if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sync/local: delete %q: %w", key, err)
	}
	return nil
}

// List enumerates all regular objects matching prefix under RootDir.
func (b *LocalBackend) List(ctx context.Context, prefix string) ([]RemoteObject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normPrefix, err := normalizePrefix(prefix)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(b.rootDir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("sync/local: stat root: %w", err)
	}

	var objects []RemoteObject
	err = filepath.WalkDir(b.rootDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !compat.IsPathUnderParent(b.rootDir, p) {
			return nil
		}
		base := d.Name()
		if strings.HasPrefix(base, ".vw-tmp-") || strings.HasSuffix(base, ".tmp") {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(b.rootDir, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if normPrefix != "" && !strings.HasPrefix(key, normPrefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// Compute lightweight ETag from size and mtime without reading full payload.
		etagSum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", key, info.Size(), info.ModTime().UnixNano())))
		objects = append(objects, RemoteObject{
			Key:     key,
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
			ETag:    hex.EncodeToString(etagSum[:8]),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("sync/local: list %q: %w", prefix, err)
	}
	sort.Slice(objects, func(i, j int) bool {
		return objects[i].Key < objects[j].Key
	})
	return objects, nil
}

// CheckHealth ensures RootDir exists and is writable.
func (b *LocalBackend) CheckHealth(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(b.rootDir, 0o700); err != nil {
		return fmt.Errorf("sync/local: create root_dir: %w", err)
	}
	probe, err := os.CreateTemp(b.rootDir, ".vw-tmp-health-*")
	if err != nil {
		return fmt.Errorf("sync/local: root_dir not writable: %w", err)
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return nil
}
