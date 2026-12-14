package sync

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"voidwaifu/internal/compat"
)

const (
	RemoteHeaderKey   = "vault.vwheader"
	RemoteManifestKey = "manifest.vwman"

	localConfigFilename = ".voidwaifu-sync.json"
	localStateFilename  = ".voidwaifu-sync-state.json"

	maxSyncWorkers = 6
)

var blindedObjectKeyPattern = regexp.MustCompile(`^objects/[0-9a-f]{64}\.vwenc$`)

// SyncConfig is persisted locally at <userRoot>/.voidwaifu-sync.json (mode 0600).
// It NEVER stores the plaintext vault passphrase or recovery secret key.
type SyncConfig struct {
	Provider         string        `json:"provider"` // "gdrive", "gcs", or "local"
	GDrive           *GDriveConfig `json:"gdrive,omitempty"`
	GCS              *GCSConfig    `json:"gcs,omitempty"`
	Local            *LocalConfig  `json:"local,omitempty"`
	IncludeSecrets   bool          `json:"include_secrets"`
	AutoRotateDays   int           `json:"auto_rotate_days,omitempty"`
	VaultID          string        `json:"vault_id,omitempty"`
	LastSeenSeq      uint64        `json:"last_seen_seq,omitempty"`
	CurrentEpoch     uint64        `json:"current_epoch,omitempty"`
	PinnedSignPubKey []byte        `json:"pinned_sign_pub_key,omitempty"`
}

// LocalFileRecord tracks the last synchronized baseline hash for three-way merges.
type LocalFileRecord struct {
	RelPath string    `json:"rel_path"`
	SHA256  string    `json:"sha256"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	Domain  uint8     `json:"domain"`
}

// LocalSyncState is persisted at <userRoot>/.voidwaifu-sync-state.json (mode 0600)
// to enforce anti-rollback sequence pinning and Ed25519 signing key pinning.
type LocalSyncState struct {
	VaultID               string                     `json:"vault_id,omitempty"`
	LastSeenSeq           uint64                     `json:"last_seen_seq"`
	CurrentEpoch          uint64                     `json:"current_epoch"`
	PinnedVaultSignPubKey []byte                     `json:"pinned_vault_sign_pub_key,omitempty"`
	LastSyncAt            time.Time                  `json:"last_sync_at,omitempty"`
	BaseFiles             map[string]LocalFileRecord `json:"base_files,omitempty"`
}

// VaultSession holds active derived cryptographic keys in memory only.
// All sensitive slices are zeroized immediately when Lock() is called.
type VaultSession struct {
	VaultID          string
	Salt             []byte
	Argon2           Argon2Params
	RootKey          []byte
	SecretsDomainKey []byte
	SignPubKey       ed25519.PublicKey
	SignPrivKey      ed25519.PrivateKey
	X25519PrivKey    *ecdh.PrivateKey
	X25519PubKey     []byte
	MLKEM768PrivKey  *mlkem.DecapsulationKey768
	MLKEM768Seed     []byte
	MLKEM768PubKey   []byte
	CurrentEpoch     uint64
	ChainKey         []byte
	EpochKeys        map[uint64]*EpochKeyMaterial
	LastHealRecord   *PQHealRecord
}

// Zeroize wipes all sensitive key material from memory.
func (s *VaultSession) Zeroize() {
	if s == nil {
		return
	}
	Zeroize(s.RootKey)
	Zeroize(s.SecretsDomainKey)
	Zeroize(s.SignPrivKey)
	Zeroize(s.MLKEM768Seed)
	Zeroize(s.ChainKey)
	for id, mat := range s.EpochKeys {
		mat.Zeroize()
		delete(s.EpochKeys, id)
	}
	s.RootKey = nil
	s.SecretsDomainKey = nil
	s.SignPrivKey = nil
	s.X25519PrivKey = nil
	s.MLKEM768PrivKey = nil
	s.MLKEM768Seed = nil
	s.ChainKey = nil
}

func (s *VaultSession) currentEpochMaterial() (*EpochKeyMaterial, error) {
	if s == nil {
		return nil, ErrVaultLocked
	}
	mat, ok := s.EpochKeys[s.CurrentEpoch]
	if !ok || mat == nil {
		return nil, ErrEpochKeyUnavailable
	}
	return mat, nil
}

func (s *VaultSession) epochMaterial(epochID uint64) (*EpochKeyMaterial, error) {
	if s == nil {
		return nil, ErrVaultLocked
	}
	mat, ok := s.EpochKeys[epochID]
	if !ok || mat == nil {
		return nil, ErrEpochKeyUnavailable
	}
	return mat, nil
}

func (s *VaultSession) toKeyringEnvelope() *KeyringEnvelope {
	epochCopy := make(map[uint64]*EpochKeyMaterial, len(s.EpochKeys))
	for id, mat := range s.EpochKeys {
		epochCopy[id] = &EpochKeyMaterial{
			EpochID:         mat.EpochID,
			EpochSalt:       append([]byte(nil), mat.EpochSalt...),
			EpochKEK:        append([]byte(nil), mat.EpochKEK...),
			EpochNameKey:    append([]byte(nil), mat.EpochNameKey...),
			SecretsEpochKEK: append([]byte(nil), mat.SecretsEpochKEK...),
			CreatedAt:       mat.CreatedAt,
		}
	}
	return &KeyringEnvelope{
		Version:       ProtocolVersion,
		VaultID:       s.VaultID,
		SignPrivKey:   append([]byte(nil), s.SignPrivKey...),
		X25519PrivKey: append([]byte(nil), s.X25519PrivKey.Bytes()...),
		MLKEM768Seed:  append([]byte(nil), s.MLKEM768Seed...),
		CurrentEpoch:  s.CurrentEpoch,
		ChainKey:      append([]byte(nil), s.ChainKey...),
		EpochKeys:     epochCopy,
	}
}

func (s *VaultSession) toVaultHeader() *VaultHeader {
	return &VaultHeader{
		Version:        ProtocolVersion,
		VaultID:        s.VaultID,
		Salt:           append([]byte(nil), s.Salt...),
		Argon2:         s.Argon2,
		SignPubKey:     append([]byte(nil), s.SignPubKey...),
		X25519PubKey:   append([]byte(nil), s.X25519PubKey...),
		MLKEM768PubKey: append([]byte(nil), s.MLKEM768PubKey...),
		CurrentEpoch:   s.CurrentEpoch,
		LastHealRecord: s.LastHealRecord,
	}
}

// SyncStats reports metrics from a Push, Pull, or Sync operation.
type SyncStats struct {
	Uploaded        int      `json:"uploaded"`
	Downloaded      int      `json:"downloaded"`
	Deleted         int      `json:"deleted"`
	Skipped         int      `json:"skipped"`
	BytesUploaded   int64    `json:"bytes_uploaded"`
	BytesDownloaded int64    `json:"bytes_downloaded"`
	EpochID         uint64   `json:"epoch_id"`
	Sequence        uint64   `json:"sequence"`
	DurationMs      int64    `json:"duration_ms"`
	Conflicts       []string `json:"conflicts,omitempty"`
}

// SyncStatus summarizes the vault's configuration, lock state, and security posture.
type SyncStatus struct {
	Configured               bool      `json:"configured"`
	Unlocked                 bool      `json:"unlocked"`
	Provider                 string    `json:"provider"`
	VaultID                  string    `json:"vault_id,omitempty"`
	CurrentEpoch             uint64    `json:"current_epoch"`
	Sequence                 uint64    `json:"sequence"`
	LastSyncAt               time.Time `json:"last_sync_at,omitempty"`
	IncludeSecrets           bool      `json:"include_secrets"`
	PostQuantum              bool      `json:"post_quantum"`
	ForwardSecrecy           bool      `json:"forward_secrecy"`
	RemoteHealthy            bool      `json:"remote_healthy"`
	PinnedSignKeyFingerprint string    `json:"pinned_sign_key_fingerprint,omitempty"`
}

// Manager coordinates high-assurance encrypted sync for a SillyTavern/VoidWaifu user data root.
type Manager struct {
	mu            sync.Mutex
	userRoot      string
	cfg           SyncConfig
	state         LocalSyncState
	backend       RemoteBackend
	session       *VaultSession
	configured    bool
	remoteHealthy bool
}

// NewManager creates a sync Manager rooted at userRoot and loads any existing
// local sync configuration and pinned anti-rollback state.
func NewManager(userRoot string) *Manager {
	absRoot, err := filepath.Abs(userRoot)
	if err != nil {
		absRoot = userRoot
	}
	m := &Manager{
		userRoot: absRoot,
		state: LocalSyncState{
			BaseFiles: make(map[string]LocalFileRecord),
		},
	}
	m.loadLocalFilesLocked()
	return m
}

func (m *Manager) configPath() string {
	return filepath.Join(m.userRoot, localConfigFilename)
}

func (m *Manager) statePath() string {
	return filepath.Join(m.userRoot, localStateFilename)
}

func (m *Manager) loadLocalFilesLocked() {
	if data, err := os.ReadFile(m.statePath()); err == nil {
		var st LocalSyncState
		if json.Unmarshal(data, &st) == nil {
			if st.BaseFiles == nil {
				st.BaseFiles = make(map[string]LocalFileRecord)
			}
			m.state = st
		}
	}
	if data, err := os.ReadFile(m.configPath()); err == nil {
		var cfg SyncConfig
		if json.Unmarshal(data, &cfg) == nil && cfg.Provider != "" {
			if b, err := buildBackend(cfg); err == nil {
				m.cfg = cfg
				m.backend = b
				m.configured = true
				// Reconcile pinned metadata taking the monotonic maximum for anti-rollback.
				if cfg.VaultID != "" && m.state.VaultID == "" {
					m.state.VaultID = cfg.VaultID
				}
				if cfg.LastSeenSeq > m.state.LastSeenSeq {
					m.state.LastSeenSeq = cfg.LastSeenSeq
				}
				if cfg.CurrentEpoch > m.state.CurrentEpoch {
					m.state.CurrentEpoch = cfg.CurrentEpoch
				}
				if len(cfg.PinnedSignPubKey) > 0 && len(m.state.PinnedVaultSignPubKey) == 0 {
					m.state.PinnedVaultSignPubKey = append([]byte(nil), cfg.PinnedSignPubKey...)
				}
			}
		}
	}
}

func (m *Manager) persistLocked() error {
	m.cfg.VaultID = m.state.VaultID
	m.cfg.LastSeenSeq = m.state.LastSeenSeq
	m.cfg.CurrentEpoch = m.state.CurrentEpoch
	if len(m.state.PinnedVaultSignPubKey) > 0 {
		m.cfg.PinnedSignPubKey = append([]byte(nil), m.state.PinnedVaultSignPubKey...)
	}

	cfgBytes, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("sync: marshal config: %w", err)
	}
	if err := compat.WriteFileAtomic(m.configPath(), cfgBytes, 0o600); err != nil {
		return fmt.Errorf("sync: write config: %w", err)
	}

	stateBytes, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return fmt.Errorf("sync: marshal state: %w", err)
	}
	if err := compat.WriteFileAtomic(m.statePath(), stateBytes, 0o600); err != nil {
		return fmt.Errorf("sync: write state: %w", err)
	}
	return nil
}

func buildBackend(cfg SyncConfig) (RemoteBackend, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "gdrive":
		if cfg.GDrive == nil {
			return nil, errors.New("sync: gdrive configuration is required")
		}
		return NewGDriveBackend(*cfg.GDrive)
	case "gcs":
		if cfg.GCS == nil {
			return nil, errors.New("sync: gcs configuration is required")
		}
		return NewGCSBackend(*cfg.GCS)
	case "local":
		if cfg.Local == nil {
			return nil, errors.New("sync: local configuration is required")
		}
		return NewLocalBackend(*cfg.Local)
	default:
		return nil, fmt.Errorf("sync: unsupported provider %q (expected gdrive, gcs, or local)", cfg.Provider)
	}
}

func backendTargetID(cfg SyncConfig) string {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "gdrive":
		if cfg.GDrive != nil {
			return "gdrive:" + cfg.GDrive.Space + ":" + cfg.GDrive.FolderID + ":" + cfg.GDrive.APIBaseURL
		}
	case "gcs":
		if cfg.GCS != nil {
			return "gcs:" + cfg.GCS.Bucket + ":" + cfg.GCS.Prefix + ":" + cfg.GCS.APIBaseURL
		}
	case "local":
		if cfg.Local != nil {
			return "local:" + cfg.Local.RootDir
		}
	}
	return cfg.Provider
}

// Configure validates cfg, initializes the configured RemoteBackend, and persists local settings (0600).
func (m *Manager) Configure(cfg SyncConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cfg.Provider = strings.ToLower(strings.TrimSpace(cfg.Provider))
	b, err := buildBackend(cfg)
	if err != nil {
		return err
	}

	prevTarget := backendTargetID(m.cfg)
	nextTarget := backendTargetID(cfg)
	sameTarget := m.configured && prevTarget == nextTarget

	if sameTarget {
		// Preserve pinned anti-rollback state when updating settings on the same remote.
		if cfg.VaultID == "" {
			cfg.VaultID = m.state.VaultID
		}
		if cfg.LastSeenSeq < m.state.LastSeenSeq {
			cfg.LastSeenSeq = m.state.LastSeenSeq
		}
		if cfg.CurrentEpoch < m.state.CurrentEpoch {
			cfg.CurrentEpoch = m.state.CurrentEpoch
		}
		if len(cfg.PinnedSignPubKey) == 0 && len(m.state.PinnedVaultSignPubKey) > 0 {
			cfg.PinnedSignPubKey = append([]byte(nil), m.state.PinnedVaultSignPubKey...)
		}
	} else {
		// Switching to a new remote backend resets session and loads any explicit pins in cfg.
		if m.session != nil {
			m.session.Zeroize()
			m.session = nil
		}
		m.state = LocalSyncState{
			VaultID:               cfg.VaultID,
			LastSeenSeq:           cfg.LastSeenSeq,
			CurrentEpoch:          cfg.CurrentEpoch,
			PinnedVaultSignPubKey: append([]byte(nil), cfg.PinnedSignPubKey...),
			BaseFiles:             make(map[string]LocalFileRecord),
		}
	}

	m.cfg = cfg
	m.backend = b
	m.configured = true
	return m.persistLocked()
}

// Status returns a point-in-time snapshot of the vault's status and security flags.
func (m *Manager) Status() SyncStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() SyncStatus {
	epoch := m.state.CurrentEpoch
	vaultID := m.state.VaultID
	signPub := m.state.PinnedVaultSignPubKey
	if m.session != nil {
		epoch = m.session.CurrentEpoch
		vaultID = m.session.VaultID
		signPub = m.session.SignPubKey
	}
	return SyncStatus{
		Configured:               m.configured,
		Unlocked:                 m.session != nil,
		Provider:                 m.cfg.Provider,
		VaultID:                  vaultID,
		CurrentEpoch:             epoch,
		Sequence:                 m.state.LastSeenSeq,
		LastSyncAt:               m.state.LastSyncAt,
		IncludeSecrets:           m.cfg.IncludeSecrets,
		PostQuantum:              true,
		ForwardSecrecy:           true,
		RemoteHealthy:            m.remoteHealthy,
		PinnedSignKeyFingerprint: KeyFingerprint(signPub),
	}
}

// InitVault initializes a brand-new zero-knowledge encrypted vault on the configured remote.
// It returns the one-time Recovery Secret Key ("vwk1-...") that the user MUST save offline.
func (m *Manager) InitVault(ctx context.Context, passphrase string) (string, SyncStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.configured || m.backend == nil {
		return "", m.statusLocked(), errors.New("sync: configure a remote backend before initializing vault")
	}
	if passphrase == "" {
		return "", m.statusLocked(), errors.New("sync: passphrase must not be empty")
	}

	if err := m.backend.CheckHealth(ctx); err != nil {
		m.remoteHealthy = false
		return "", m.statusLocked(), fmt.Errorf("sync: remote backend health check failed: %w", err)
	}

	salt, err := randomBytes(32)
	if err != nil {
		return "", m.statusLocked(), err
	}
	recoveryKeyStr, recoveryKeyRaw, err := GenerateRecoveryKey()
	if err != nil {
		return "", m.statusLocked(), err
	}
	defer Zeroize(recoveryKeyRaw)

	params := activeArgon2Params()
	rootKey, err := DeriveRootKey(passphrase, recoveryKeyRaw, salt, params)
	if err != nil {
		return "", m.statusLocked(), err
	}
	secretsDomainKey, err := DeriveSecretsDomainKey(rootKey, salt)
	if err != nil {
		Zeroize(rootKey)
		return "", m.statusLocked(), err
	}

	signPub, signPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		Zeroize(rootKey)
		Zeroize(secretsDomainKey)
		return "", m.statusLocked(), fmt.Errorf("sync: generate Ed25519 keypair: %w", err)
	}
	x25519Priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		Zeroize(rootKey)
		Zeroize(secretsDomainKey)
		Zeroize(signPriv)
		return "", m.statusLocked(), fmt.Errorf("sync: generate X25519 keypair: %w", err)
	}
	mlkemPriv, err := mlkem.GenerateKey768()
	if err != nil {
		Zeroize(rootKey)
		Zeroize(secretsDomainKey)
		Zeroize(signPriv)
		return "", m.statusLocked(), fmt.Errorf("sync: generate ML-KEM-768 keypair: %w", err)
	}

	initChainKey, err := randomBytes(32)
	if err != nil {
		Zeroize(rootKey)
		Zeroize(secretsDomainKey)
		Zeroize(signPriv)
		return "", m.statusLocked(), err
	}
	epoch1, healRec, err := HealEpochHybridPQ(1, initChainKey, secretsDomainKey, x25519Priv, mlkemPriv)
	if err != nil {
		Zeroize(initChainKey)
		Zeroize(rootKey)
		Zeroize(secretsDomainKey)
		Zeroize(signPriv)
		return "", m.statusLocked(), err
	}

	vaultID := compat.RandomHex(16)
	sess := &VaultSession{
		VaultID:          vaultID,
		Salt:             salt,
		Argon2:           params,
		RootKey:          rootKey,
		SecretsDomainKey: secretsDomainKey,
		SignPubKey:       signPub,
		SignPrivKey:      signPriv,
		X25519PrivKey:    x25519Priv,
		X25519PubKey:     x25519Priv.PublicKey().Bytes(),
		MLKEM768PrivKey:  mlkemPriv,
		MLKEM768Seed:     mlkemPriv.Bytes(),
		MLKEM768PubKey:   mlkemPriv.EncapsulationKey().Bytes(),
		CurrentEpoch:     1,
		ChainKey:         initChainKey,
		EpochKeys:        map[uint64]*EpochKeyMaterial{1: epoch1},
		LastHealRecord:   healRec,
	}

	if err := m.uploadHeaderLocked(ctx, sess); err != nil {
		sess.Zeroize()
		return "", m.statusLocked(), err
	}

	genesisManifest := &ManifestPayload{
		Version:   ProtocolVersion,
		VaultID:   vaultID,
		EpochID:   1,
		Seq:       0,
		UpdatedAt: time.Now().UTC(),
		Files:     make(map[string]ManifestFile),
	}
	if err := m.uploadManifestLocked(ctx, sess, genesisManifest); err != nil {
		sess.Zeroize()
		return "", m.statusLocked(), err
	}

	if m.session != nil {
		m.session.Zeroize()
	}
	m.session = sess
	m.remoteHealthy = true
	m.state = LocalSyncState{
		VaultID:               vaultID,
		LastSeenSeq:           0,
		CurrentEpoch:          1,
		PinnedVaultSignPubKey: append([]byte(nil), signPub...),
		LastSyncAt:            time.Now().UTC(),
		BaseFiles:             make(map[string]LocalFileRecord),
	}
	if err := m.persistLocked(); err != nil {
		return "", m.statusLocked(), err
	}
	return recoveryKeyStr, m.statusLocked(), nil
}

// Unlock derives the RootKey from passphrase + recoveryKey, authenticates vault.vwheader,
// verifies Ed25519 signatures (including pinned key equality), and unlocks the session in RAM.
func (m *Manager) Unlock(ctx context.Context, passphrase, recoveryKey string) (SyncStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.configured || m.backend == nil {
		return m.statusLocked(), errors.New("sync: configure a remote backend before unlocking vault")
	}
	rawRec, err := ParseRecoveryKey(recoveryKey)
	if err != nil {
		return m.statusLocked(), err
	}
	defer Zeroize(rawRec)

	hdr, err := m.fetchAndVerifyHeaderLocked(ctx, m.state.PinnedVaultSignPubKey)
	if err != nil {
		return m.statusLocked(), err
	}
	if m.state.VaultID != "" && hdr.VaultID != m.state.VaultID {
		return m.statusLocked(), ErrSignatureInvalid
	}

	rootKey, err := DeriveRootKey(passphrase, rawRec, hdr.Salt, hdr.Argon2)
	if err != nil {
		return m.statusLocked(), err
	}
	sess, err := buildSessionFromHeader(rootKey, hdr)
	if err != nil {
		Zeroize(rootKey)
		return m.statusLocked(), err
	}

	if m.session != nil {
		m.session.Zeroize()
	}
	m.session = sess
	m.remoteHealthy = true

	m.state.VaultID = hdr.VaultID
	m.state.PinnedVaultSignPubKey = append([]byte(nil), hdr.SignPubKey...)
	if hdr.CurrentEpoch > m.state.CurrentEpoch {
		m.state.CurrentEpoch = hdr.CurrentEpoch
	}
	if m.state.BaseFiles == nil {
		m.state.BaseFiles = make(map[string]LocalFileRecord)
	}
	if err := m.persistLocked(); err != nil {
		return m.statusLocked(), err
	}
	return m.statusLocked(), nil
}

// Lock immediately zeroizes all derived keys in RAM and locks the vault.
func (m *Manager) Lock() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != nil {
		m.session.Zeroize()
		m.session = nil
	}
}

func buildSessionFromHeader(rootKey []byte, hdr *VaultHeader) (*VaultSession, error) {
	env, err := OpenVaultHeader(rootKey, hdr)
	if err != nil {
		return nil, err
	}
	secretsDomainKey, err := DeriveSecretsDomainKey(rootKey, hdr.Salt)
	if err != nil {
		env.Zeroize()
		return nil, err
	}
	x25519Priv, err := ecdh.X25519().NewPrivateKey(env.X25519PrivKey)
	if err != nil {
		env.Zeroize()
		Zeroize(secretsDomainKey)
		return nil, fmt.Errorf("sync: restore X25519 private key: %w", err)
	}
	if !bytes.Equal(x25519Priv.PublicKey().Bytes(), hdr.X25519PubKey) {
		env.Zeroize()
		Zeroize(secretsDomainKey)
		return nil, ErrTamperedData
	}
	mlkemPriv, err := mlkem.NewDecapsulationKey768(env.MLKEM768Seed)
	if err != nil {
		env.Zeroize()
		Zeroize(secretsDomainKey)
		return nil, fmt.Errorf("sync: restore ML-KEM-768 private key: %w", err)
	}
	if !bytes.Equal(mlkemPriv.EncapsulationKey().Bytes(), hdr.MLKEM768PubKey) {
		env.Zeroize()
		Zeroize(secretsDomainKey)
		return nil, ErrTamperedData
	}

	// Copy keys into VaultSession and wipe temporary envelope slices.
	signPriv := append([]byte(nil), env.SignPrivKey...)
	mlkemSeed := append([]byte(nil), env.MLKEM768Seed...)
	chainKey := append([]byte(nil), env.ChainKey...)
	epochKeys := make(map[uint64]*EpochKeyMaterial, len(env.EpochKeys))
	for id, mat := range env.EpochKeys {
		if mat == nil {
			continue
		}
		epochKeys[id] = &EpochKeyMaterial{
			EpochID:         mat.EpochID,
			EpochSalt:       append([]byte(nil), mat.EpochSalt...),
			EpochKEK:        append([]byte(nil), mat.EpochKEK...),
			EpochNameKey:    append([]byte(nil), mat.EpochNameKey...),
			SecretsEpochKEK: append([]byte(nil), mat.SecretsEpochKEK...),
			CreatedAt:       mat.CreatedAt,
		}
	}
	env.Zeroize()

	return &VaultSession{
		VaultID:          hdr.VaultID,
		Salt:             append([]byte(nil), hdr.Salt...),
		Argon2:           hdr.Argon2,
		RootKey:          rootKey,
		SecretsDomainKey: secretsDomainKey,
		SignPubKey:       ed25519.PublicKey(append([]byte(nil), hdr.SignPubKey...)),
		SignPrivKey:      ed25519.PrivateKey(signPriv),
		X25519PrivKey:    x25519Priv,
		X25519PubKey:     append([]byte(nil), hdr.X25519PubKey...),
		MLKEM768PrivKey:  mlkemPriv,
		MLKEM768Seed:     mlkemSeed,
		MLKEM768PubKey:   append([]byte(nil), hdr.MLKEM768PubKey...),
		CurrentEpoch:     hdr.CurrentEpoch,
		ChainKey:         chainKey,
		EpochKeys:        epochKeys,
		LastHealRecord:   hdr.LastHealRecord,
	}, nil
}

func (m *Manager) fetchAndVerifyHeaderLocked(ctx context.Context, pinnedSignPub []byte) (*VaultHeader, error) {
	raw, err := m.backend.Get(ctx, RemoteHeaderKey)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrVaultNotInitialized
		}
		m.remoteHealthy = false
		return nil, fmt.Errorf("sync: fetch vault header: %w", err)
	}
	var hdr VaultHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		return nil, fmt.Errorf("sync: decode vault header: %w", err)
	}
	if err := VerifyVaultHeader(&hdr, pinnedSignPub); err != nil {
		return nil, err
	}
	return &hdr, nil
}

func (m *Manager) refreshSessionFromRemoteHeaderLocked(ctx context.Context) error {
	if m.session == nil {
		return ErrVaultLocked
	}
	hdr, err := m.fetchAndVerifyHeaderLocked(ctx, m.session.SignPubKey)
	if err != nil {
		return err
	}
	if hdr.VaultID != m.session.VaultID {
		return ErrSignatureInvalid
	}
	rootKeyCopy := append([]byte(nil), m.session.RootKey...)
	nextSess, err := buildSessionFromHeader(rootKeyCopy, hdr)
	if err != nil {
		Zeroize(rootKeyCopy)
		return err
	}
	m.session.Zeroize()
	m.session = nextSess
	if hdr.CurrentEpoch > m.state.CurrentEpoch {
		m.state.CurrentEpoch = hdr.CurrentEpoch
	}
	return nil
}

func (m *Manager) uploadHeaderLocked(ctx context.Context, sess *VaultSession) error {
	hdr := sess.toVaultHeader()
	env := sess.toKeyringEnvelope()
	defer env.Zeroize()
	if err := SealVaultHeader(sess.RootKey, hdr, env, sess.SignPrivKey); err != nil {
		return err
	}
	raw, err := json.Marshal(hdr)
	if err != nil {
		return fmt.Errorf("sync: marshal vault header: %w", err)
	}
	if err := m.backend.Put(ctx, RemoteHeaderKey, raw); err != nil {
		m.remoteHealthy = false
		return fmt.Errorf("sync: upload vault header: %w", err)
	}
	return nil
}

func (m *Manager) uploadManifestLocked(ctx context.Context, sess *VaultSession, payload *ManifestPayload) error {
	epochMat, err := sess.epochMaterial(payload.EpochID)
	if err != nil {
		return err
	}
	signed, err := SealManifest(payload, epochMat.EpochKEK, sess.SignPrivKey)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(signed)
	if err != nil {
		return fmt.Errorf("sync: marshal signed manifest: %w", err)
	}
	if err := m.backend.Put(ctx, RemoteManifestKey, raw); err != nil {
		m.remoteHealthy = false
		return fmt.Errorf("sync: upload manifest: %w", err)
	}
	return nil
}

// fetchVerifiedManifestLocked fetches manifest.vwman, verifies its Ed25519 signature and
// anti-rollback monotonicity, refreshes vault.vwheader if a newer epoch was rotated on
// another device, and decrypts the ManifestPayload.
func (m *Manager) fetchVerifiedManifestLocked(ctx context.Context) (*ManifestPayload, bool, error) {
	raw, err := m.backend.Get(ctx, RemoteManifestKey)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		m.remoteHealthy = false
		return nil, false, fmt.Errorf("sync: fetch manifest: %w", err)
	}
	var signed SignedManifest
	if err := json.Unmarshal(raw, &signed); err != nil {
		return nil, false, fmt.Errorf("sync: decode signed manifest: %w", err)
	}
	pinnedPub := m.state.PinnedVaultSignPubKey
	if len(pinnedPub) == 0 && m.session != nil {
		pinnedPub = m.session.SignPubKey
	}
	if err := VerifyManifestEnvelope(&signed, m.session.VaultID, ed25519.PublicKey(pinnedPub), m.state.LastSeenSeq); err != nil {
		return nil, false, err
	}

	// If another device rotated the vault epoch, pull the updated signed header first.
	if _, err := m.session.epochMaterial(signed.EpochID); err != nil {
		if refreshErr := m.refreshSessionFromRemoteHeaderLocked(ctx); refreshErr != nil {
			return nil, false, refreshErr
		}
	}
	epochMat, err := m.session.epochMaterial(signed.EpochID)
	if err != nil {
		return nil, false, err
	}
	payload, err := OpenManifest(&signed, epochMat.EpochKEK)
	if err != nil {
		return nil, false, err
	}
	return payload, true, nil
}

// isSecretsFile checks whether a relative path refers to secrets.json.
func isSecretsFile(relPath string) bool {
	return strings.EqualFold(path.Base(strings.ReplaceAll(relPath, "\\", "/")), "secrets.json")
}

// shouldExcludePath returns true for volatile caches, temp files, conflict backups,
// local sync metadata, and (unless includeSecrets is enabled) secrets.json.
func shouldExcludePath(relPath string, includeSecrets bool) bool {
	norm := strings.TrimPrefix(path.Clean(strings.ReplaceAll(relPath, "\\", "/")), "./")
	if norm == "" || norm == "." || norm == ".." {
		return true
	}
	base := path.Base(norm)
	if base == localConfigFilename || base == localStateFilename {
		return true
	}
	if strings.HasPrefix(base, ".vw-tmp-") || strings.HasSuffix(base, ".tmp") {
		return true
	}
	if strings.Contains(base, ".sync-conflict-") {
		return true
	}
	if base == ".DS_Store" || base == "Thumbs.db" {
		return true
	}
	for _, seg := range strings.Split(norm, "/") {
		lower := strings.ToLower(seg)
		if lower == "thumbnails" || lower == "cache" || lower == ".git" || lower == "node_modules" {
			return true
		}
	}
	if isSecretsFile(norm) && !includeSecrets {
		return true
	}
	return false
}

type scannedFile struct {
	RelPath  string
	FullPath string
	Size     int64
	SHA256   string
	ModTime  time.Time
	Mode     uint32
	Domain   uint8
}

func (m *Manager) scanLocalFilesLocked() (map[string]scannedFile, error) {
	result := make(map[string]scannedFile)
	if _, err := os.Stat(m.userRoot); errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	err := filepath.WalkDir(m.userRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == m.userRoot {
			return nil
		}
		if !compat.IsPathUnderParent(m.userRoot, p) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(m.userRoot, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			lower := strings.ToLower(d.Name())
			if lower == "thumbnails" || lower == "cache" || lower == ".git" || lower == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		// Skip symlinks and non-regular files for safety.
		if !d.Type().IsRegular() {
			return nil
		}
		if shouldExcludePath(relSlash, m.cfg.IncludeSecrets) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		dom := DomainGeneral
		if isSecretsFile(relSlash) {
			dom = DomainSecrets
		}
		result[relSlash] = scannedFile{
			RelPath:  relSlash,
			FullPath: p,
			Size:     info.Size(),
			SHA256:   hex.EncodeToString(sum[:]),
			ModTime:  info.ModTime().UTC(),
			Mode:     uint32(info.Mode().Perm()),
			Domain:   dom,
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("sync: scan local data dir: %w", err)
	}
	return result, nil
}

func splitChunks(data []byte, chunkSize int) [][]byte {
	if len(data) == 0 {
		return [][]byte{{}}
	}
	n := (len(data) + chunkSize - 1) / chunkSize
	chunks := make([][]byte, 0, n)
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunks = append(chunks, data[off:end])
	}
	return chunks
}

func workerCount(items int) int {
	if items <= 1 {
		return 1
	}
	n := runtime.NumCPU()
	if n < 2 {
		n = 2
	}
	if n > maxSyncWorkers {
		n = maxSyncWorkers
	}
	if items < n {
		return items
	}
	return n
}

func kekForDomain(mat *EpochKeyMaterial, domain uint8) []byte {
	if domain == DomainSecrets {
		return mat.SecretsEpochKEK
	}
	return mat.EpochKEK
}

func encryptAndUploadFile(
	ctx context.Context,
	backend RemoteBackend,
	epochMat *EpochKeyMaterial,
	sf scannedFile,
	rawData []byte,
) (ManifestFile, int64, error) {
	plainChunks := splitChunks(rawData, DefaultChunkSize)
	chunks := make([]ManifestChunk, len(plainChunks))

	type job struct {
		idx   int
		plain []byte
	}
	jobs := make(chan job, len(plainChunks))
	for i, pc := range plainChunks {
		jobs <- job{idx: i, plain: pc}
	}
	close(jobs)

	kek := kekForDomain(epochMat, sf.Domain)
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		firstErr    error
		totalCipher int64
	)

	workers := workerCount(len(plainChunks))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				blobIDRaw, err := randomBytes(16)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				blobIDHex := hex.EncodeToString(blobIDRaw)
				remoteKey := BlindedObjectPath(epochMat.EpochNameKey, blobIDHex)
				encBlob, err := EncryptChunk(kek, sf.Domain, epochMat.EpochID, blobIDRaw, uint32(j.idx), sf.RelPath, j.plain)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				if err := backend.Put(ctx, remoteKey, encBlob); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				chunks[j.idx] = ManifestChunk{
					Index:      uint32(j.idx),
					BlobID:     blobIDHex,
					RemoteKey:  remoteKey,
					PlainSize:  len(j.plain),
					CipherSize: len(encBlob),
				}
				totalCipher += int64(len(encBlob))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return ManifestFile{}, 0, fmt.Errorf("sync: upload %q: %w", sf.RelPath, firstErr)
	}

	mf := ManifestFile{
		RelPath: sf.RelPath,
		Size:    int64(len(rawData)),
		SHA256:  sf.SHA256,
		ModTime: sf.ModTime,
		Mode:    sf.Mode,
		Domain:  sf.Domain,
		EpochID: epochMat.EpochID,
		Chunks:  chunks,
	}
	return mf, totalCipher, nil
}

func downloadAndDecryptFile(
	ctx context.Context,
	backend RemoteBackend,
	epochKeys map[uint64]*EpochKeyMaterial,
	mf ManifestFile,
) ([]byte, int64, error) {
	epochMat, ok := epochKeys[mf.EpochID]
	if !ok || epochMat == nil {
		return nil, 0, fmt.Errorf("%w: file %q requires epoch %d", ErrEpochKeyUnavailable, mf.RelPath, mf.EpochID)
	}
	kek := kekForDomain(epochMat, mf.Domain)
	plainParts := make([][]byte, len(mf.Chunks))

	type job struct {
		pos   int
		chunk ManifestChunk
	}
	jobs := make(chan job, len(mf.Chunks))
	for i, c := range mf.Chunks {
		jobs <- job{pos: i, chunk: c}
	}
	close(jobs)

	var (
		wg              sync.WaitGroup
		mu              sync.Mutex
		firstErr        error
		totalCipherRead int64
	)

	workers := workerCount(len(mf.Chunks))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				blobIDRaw, err := hex.DecodeString(j.chunk.BlobID)
				if err != nil || len(blobIDRaw) != 16 {
					mu.Lock()
					if firstErr == nil {
						firstErr = ErrTamperedData
					}
					mu.Unlock()
					return
				}
				encBlob, err := backend.Get(ctx, j.chunk.RemoteKey)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				plain, err := DecryptChunk(kek, mf.Domain, mf.EpochID, blobIDRaw, j.chunk.Index, mf.RelPath, encBlob)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				plainParts[j.pos] = plain
				totalCipherRead += int64(len(encBlob))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, 0, fmt.Errorf("sync: download %q: %w", mf.RelPath, firstErr)
	}

	var assembled bytes.Buffer
	assembled.Grow(int(mf.Size))
	for _, part := range plainParts {
		assembled.Write(part)
	}
	out := assembled.Bytes()
	sum := sha256.Sum256(out)
	if hex.EncodeToString(sum[:]) != mf.SHA256 {
		return nil, 0, fmt.Errorf("%w: SHA-256 mismatch on %q", ErrTamperedData, mf.RelPath)
	}
	return out, totalCipherRead, nil
}

func (m *Manager) maybeAutoRotateLocked(ctx context.Context) error {
	if m.cfg.AutoRotateDays <= 0 || m.session == nil {
		return nil
	}
	cur, err := m.session.currentEpochMaterial()
	if err != nil {
		return nil
	}
	maxAge := time.Duration(m.cfg.AutoRotateDays) * 24 * time.Hour
	if !cur.CreatedAt.IsZero() && time.Since(cur.CreatedAt) >= maxAge {
		_, err := m.rotateEpochLocked(ctx, false)
		return err
	}
	return nil
}

func collectReferencedRemoteKeys(files map[string]ManifestFile) map[string]struct{} {
	used := make(map[string]struct{})
	for _, f := range files {
		for _, c := range f.Chunks {
			used[c.RemoteKey] = struct{}{}
		}
	}
	return used
}

func deleteOrphanedBlobs(ctx context.Context, backend RemoteBackend, oldFiles, newFiles map[string]ManifestFile) {
	keep := collectReferencedRemoteKeys(newFiles)
	for _, f := range oldFiles {
		for _, c := range f.Chunks {
			if _, ok := keep[c.RemoteKey]; !ok {
				_ = backend.Delete(ctx, c.RemoteKey)
			}
		}
	}
}

func buildBaseRecords(files map[string]ManifestFile, includeSecrets bool) map[string]LocalFileRecord {
	base := make(map[string]LocalFileRecord, len(files))
	for rel, mf := range files {
		if mf.Domain == DomainSecrets && !includeSecrets {
			continue
		}
		base[rel] = LocalFileRecord{
			RelPath: rel,
			SHA256:  mf.SHA256,
			Size:    mf.Size,
			ModTime: mf.ModTime,
			Domain:  mf.Domain,
		}
	}
	return base
}

// Push scans the local user data directory, deduplicates unchanged files against the remote
// manifest, concurrently uploads Padmé-padded XChaCha20-Poly1305 chunks with blinded names,
// and commits a monotonically sequenced Ed25519-signed manifest.
func (m *Manager) Push(ctx context.Context) (*SyncStats, error) {
	start := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.session == nil {
		return nil, ErrVaultLocked
	}
	if err := m.maybeAutoRotateLocked(ctx); err != nil {
		return nil, err
	}

	remoteManifest, hasRemote, err := m.fetchVerifiedManifestLocked(ctx)
	if err != nil {
		return nil, err
	}
	if !hasRemote {
		remoteManifest = &ManifestPayload{
			Version: ProtocolVersion,
			VaultID: m.session.VaultID,
			EpochID: m.session.CurrentEpoch,
			Seq:     m.state.LastSeenSeq,
			Files:   make(map[string]ManifestFile),
		}
	}

	localFiles, err := m.scanLocalFilesLocked()
	if err != nil {
		return nil, err
	}

	epochMat, err := m.session.currentEpochMaterial()
	if err != nil {
		return nil, err
	}

	stats := &SyncStats{EpochID: m.session.CurrentEpoch, Sequence: remoteManifest.Seq}
	nextFiles := make(map[string]ManifestFile, len(localFiles))
	nextDeleted := make(map[string]time.Time)
	for k, v := range remoteManifest.Deleted {
		nextDeleted[k] = v
	}

	var toUpload []scannedFile
	for rel, sf := range localFiles {
		delete(nextDeleted, rel)
		if prev, ok := remoteManifest.Files[rel]; ok &&
			prev.SHA256 == sf.SHA256 &&
			prev.Domain == sf.Domain {
			if _, hasEpoch := m.session.EpochKeys[prev.EpochID]; hasEpoch {
				nextFiles[rel] = prev
				stats.Skipped++
				continue
			}
		}
		toUpload = append(toUpload, sf)
	}
	sort.Slice(toUpload, func(i, j int) bool { return toUpload[i].RelPath < toUpload[j].RelPath })

	// Preserve remote secrets.json entry if local device has IncludeSecrets == false.
	for rel, prev := range remoteManifest.Files {
		if _, existsLocally := localFiles[rel]; !existsLocally {
			if prev.Domain == DomainSecrets && !m.cfg.IncludeSecrets {
				nextFiles[rel] = prev
				continue
			}
			nextDeleted[rel] = time.Now().UTC()
			stats.Deleted++
		}
	}

	// Upload changed/new files concurrently.
	if len(toUpload) > 0 {
		type upResult struct {
			mf    ManifestFile
			bytes int64
			err   error
		}
		results := make([]upResult, len(toUpload))
		jobs := make(chan int, len(toUpload))
		for i := range toUpload {
			jobs <- i
		}
		close(jobs)

		var wg sync.WaitGroup
		workers := workerCount(len(toUpload))
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					sf := toUpload[idx]
					rawData, err := os.ReadFile(sf.FullPath)
					if err != nil {
						results[idx].err = fmt.Errorf("sync: read %q: %w", sf.RelPath, err)
						continue
					}
					mf, cipherBytes, err := encryptAndUploadFile(ctx, m.backend, epochMat, sf, rawData)
					results[idx] = upResult{mf: mf, bytes: cipherBytes, err: err}
				}
			}()
		}
		wg.Wait()

		for _, r := range results {
			if r.err != nil {
				return nil, r.err
			}
			nextFiles[r.mf.RelPath] = r.mf
			stats.Uploaded++
			stats.BytesUploaded += r.bytes
		}
	}

	changed := stats.Uploaded > 0 || stats.Deleted > 0 || !hasRemote
	newSeq := remoteManifest.Seq
	if m.state.LastSeenSeq > newSeq {
		newSeq = m.state.LastSeenSeq
	}
	if changed {
		newSeq++
		newManifest := &ManifestPayload{
			Version:   ProtocolVersion,
			VaultID:   m.session.VaultID,
			EpochID:   m.session.CurrentEpoch,
			Seq:       newSeq,
			UpdatedAt: time.Now().UTC(),
			Files:     nextFiles,
			Deleted:   nextDeleted,
		}
		if err := m.uploadManifestLocked(ctx, m.session, newManifest); err != nil {
			return nil, err
		}
		deleteOrphanedBlobs(ctx, m.backend, remoteManifest.Files, nextFiles)
	}

	m.remoteHealthy = true
	m.state.LastSeenSeq = newSeq
	m.state.CurrentEpoch = m.session.CurrentEpoch
	m.state.LastSyncAt = time.Now().UTC()
	m.state.BaseFiles = buildBaseRecords(nextFiles, m.cfg.IncludeSecrets)
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	stats.Sequence = newSeq
	stats.DurationMs = time.Since(start).Milliseconds()
	return stats, nil
}

func writeConflictCopy(targetPath string, localBytes []byte, perm os.FileMode) error {
	ts := time.Now().UTC().Format("20060102-150405")
	conflictPath := fmt.Sprintf("%s.sync-conflict-%s", targetPath, ts)
	if perm == 0 {
		perm = 0o600
	}
	return compat.WriteFileAtomic(conflictPath, localBytes, perm)
}

func safePerm(mode uint32, domain uint8) os.FileMode {
	if domain == DomainSecrets {
		return 0o600
	}
	p := os.FileMode(mode) & 0o777
	if p == 0 {
		return 0o644
	}
	return p
}

// Pull fetches and verifies the Ed25519-signed remote manifest (enforcing anti-rollback),
// downloads changed encrypted chunks concurrently, verifies AEAD + SHA-256, and writes files atomically.
func (m *Manager) Pull(ctx context.Context) (*SyncStats, error) {
	start := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.session == nil {
		return nil, ErrVaultLocked
	}
	remoteManifest, hasRemote, err := m.fetchVerifiedManifestLocked(ctx)
	if err != nil {
		return nil, err
	}
	if !hasRemote {
		return nil, ErrNotFound
	}

	localFiles, err := m.scanLocalFilesLocked()
	if err != nil {
		return nil, err
	}

	stats := &SyncStats{
		EpochID:  remoteManifest.EpochID,
		Sequence: remoteManifest.Seq,
	}

	var toDownload []ManifestFile
	for rel, mf := range remoteManifest.Files {
		if mf.Domain == DomainSecrets && !m.cfg.IncludeSecrets {
			stats.Skipped++
			continue
		}
		if shouldExcludePath(rel, m.cfg.IncludeSecrets) {
			stats.Skipped++
			continue
		}
		targetPath := filepath.Join(m.userRoot, filepath.FromSlash(rel))
		if !compat.IsPathUnderParent(m.userRoot, targetPath) {
			return nil, fmt.Errorf("sync: unsafe remote file path %q", rel)
		}
		if lf, exists := localFiles[rel]; exists && lf.SHA256 == mf.SHA256 {
			stats.Skipped++
			continue
		}
		toDownload = append(toDownload, mf)
	}
	sort.Slice(toDownload, func(i, j int) bool { return toDownload[i].RelPath < toDownload[j].RelPath })

	if len(toDownload) > 0 {
		type dlResult struct {
			mf    ManifestFile
			plain []byte
			bytes int64
			err   error
		}
		results := make([]dlResult, len(toDownload))
		jobs := make(chan int, len(toDownload))
		for i := range toDownload {
			jobs <- i
		}
		close(jobs)

		epochSnapshot := make(map[uint64]*EpochKeyMaterial, len(m.session.EpochKeys))
		for id, mat := range m.session.EpochKeys {
			epochSnapshot[id] = mat
		}

		var wg sync.WaitGroup
		workers := workerCount(len(toDownload))
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					mf := toDownload[idx]
					plain, cipherBytes, err := downloadAndDecryptFile(ctx, m.backend, epochSnapshot, mf)
					results[idx] = dlResult{mf: mf, plain: plain, bytes: cipherBytes, err: err}
				}
			}()
		}
		wg.Wait()

		for _, r := range results {
			if r.err != nil {
				return nil, r.err
			}
			targetPath := filepath.Join(m.userRoot, filepath.FromSlash(r.mf.RelPath))
			// Preserve conflicting local modifications without data loss.
			if lf, exists := localFiles[r.mf.RelPath]; exists && lf.SHA256 != r.mf.SHA256 {
				baseRec, hadBase := m.state.BaseFiles[r.mf.RelPath]
				if !hadBase || lf.SHA256 != baseRec.SHA256 {
					if localBytes, readErr := os.ReadFile(targetPath); readErr == nil {
						_ = writeConflictCopy(targetPath, localBytes, safePerm(lf.Mode, lf.Domain))
						stats.Conflicts = append(stats.Conflicts, r.mf.RelPath)
					}
				}
			}
			if err := compat.WriteFileAtomic(targetPath, r.plain, safePerm(r.mf.Mode, r.mf.Domain)); err != nil {
				return nil, fmt.Errorf("sync: write pulled file %q: %w", r.mf.RelPath, err)
			}
			stats.Downloaded++
			stats.BytesDownloaded += r.bytes
		}
	}

	// Propagate remote deletions for locally unmodified files.
	for rel := range remoteManifest.Deleted {
		if _, activeOnRemote := remoteManifest.Files[rel]; activeOnRemote {
			continue
		}
		if isSecretsFile(rel) && !m.cfg.IncludeSecrets {
			continue
		}
		lf, existsLocally := localFiles[rel]
		if !existsLocally {
			continue
		}
		if baseRec, hadBase := m.state.BaseFiles[rel]; hadBase && lf.SHA256 == baseRec.SHA256 {
			targetPath := filepath.Join(m.userRoot, filepath.FromSlash(rel))
			if compat.IsPathUnderParent(m.userRoot, targetPath) {
				if err := os.Remove(targetPath); err == nil {
					stats.Deleted++
				}
			}
		}
	}

	m.remoteHealthy = true
	m.state.LastSeenSeq = remoteManifest.Seq
	m.state.CurrentEpoch = m.session.CurrentEpoch
	m.state.LastSyncAt = time.Now().UTC()
	m.state.BaseFiles = buildBaseRecords(remoteManifest.Files, m.cfg.IncludeSecrets)
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	stats.DurationMs = time.Since(start).Milliseconds()
	return stats, nil
}

// Sync performs a bidirectional three-way sync comparing local files, local baseline state,
// and the verified remote manifest. Divergent modifications are preserved as conflict copies.
func (m *Manager) Sync(ctx context.Context) (*SyncStats, error) {
	start := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.session == nil {
		return nil, ErrVaultLocked
	}
	if err := m.maybeAutoRotateLocked(ctx); err != nil {
		return nil, err
	}

	remoteManifest, hasRemote, err := m.fetchVerifiedManifestLocked(ctx)
	if err != nil {
		return nil, err
	}
	if !hasRemote {
		remoteManifest = &ManifestPayload{
			Version: ProtocolVersion,
			VaultID: m.session.VaultID,
			EpochID: m.session.CurrentEpoch,
			Seq:     m.state.LastSeenSeq,
			Files:   make(map[string]ManifestFile),
		}
	}

	localFiles, err := m.scanLocalFilesLocked()
	if err != nil {
		return nil, err
	}

	allPaths := make(map[string]struct{})
	for p := range localFiles {
		allPaths[p] = struct{}{}
	}
	for p := range remoteManifest.Files {
		allPaths[p] = struct{}{}
	}
	for p := range m.state.BaseFiles {
		allPaths[p] = struct{}{}
	}

	var sortedPaths []string
	for p := range allPaths {
		sortedPaths = append(sortedPaths, p)
	}
	sort.Strings(sortedPaths)

	stats := &SyncStats{
		EpochID:  m.session.CurrentEpoch,
		Sequence: remoteManifest.Seq,
	}

	var (
		toDownload   []ManifestFile
		toUpload     []scannedFile
		deleteLocal  []string
		nextFiles    = make(map[string]ManifestFile)
		nextDeleted  = make(map[string]time.Time)
		remoteMutate bool
	)
	for k, v := range remoteManifest.Deleted {
		nextDeleted[k] = v
	}

	for _, rel := range sortedPaths {
		lf, hasLocal := localFiles[rel]
		rf, hasRemoteFile := remoteManifest.Files[rel]
		bf, hasBase := m.state.BaseFiles[rel]

		if (hasRemoteFile && rf.Domain == DomainSecrets && !m.cfg.IncludeSecrets) ||
			(isSecretsFile(rel) && !m.cfg.IncludeSecrets) {
			if hasRemoteFile {
				nextFiles[rel] = rf
			}
			stats.Skipped++
			continue
		}
		if shouldExcludePath(rel, m.cfg.IncludeSecrets) {
			stats.Skipped++
			continue
		}

		localChanged := hasLocal != hasBase || (hasLocal && hasBase && lf.SHA256 != bf.SHA256)
		remoteChanged := hasRemoteFile != hasBase || (hasRemoteFile && hasBase && rf.SHA256 != bf.SHA256)

		switch {
		case hasLocal && hasRemoteFile && lf.SHA256 == rf.SHA256:
			nextFiles[rel] = rf
			delete(nextDeleted, rel)
			stats.Skipped++

		case !localChanged && remoteChanged:
			if hasRemoteFile {
				toDownload = append(toDownload, rf)
				nextFiles[rel] = rf
				delete(nextDeleted, rel)
			} else if hasLocal {
				deleteLocal = append(deleteLocal, rel)
			}

		case localChanged && !remoteChanged:
			if hasLocal {
				toUpload = append(toUpload, lf)
				delete(nextDeleted, rel)
				remoteMutate = true
			} else if hasRemoteFile {
				nextDeleted[rel] = time.Now().UTC()
				stats.Deleted++
				remoteMutate = true
			}

		case localChanged && remoteChanged:
			if hasLocal && hasRemoteFile {
				// Both modified with distinct hashes: preserve local as conflict copy, pull remote.
				toDownload = append(toDownload, rf)
				nextFiles[rel] = rf
				delete(nextDeleted, rel)
			} else if hasLocal && !hasRemoteFile {
				// Deleted remotely but modified locally: re-upload local copy so data is not lost.
				toUpload = append(toUpload, lf)
				delete(nextDeleted, rel)
				remoteMutate = true
			} else if !hasLocal && hasRemoteFile {
				// Deleted locally but modified remotely: restore remote version.
				toDownload = append(toDownload, rf)
				nextFiles[rel] = rf
				delete(nextDeleted, rel)
			}

		default:
			if hasRemoteFile {
				nextFiles[rel] = rf
			}
			stats.Skipped++
		}
	}

	// Execute downloads concurrently.
	if len(toDownload) > 0 {
		type dlResult struct {
			mf    ManifestFile
			plain []byte
			bytes int64
			err   error
		}
		results := make([]dlResult, len(toDownload))
		jobs := make(chan int, len(toDownload))
		for i := range toDownload {
			jobs <- i
		}
		close(jobs)

		epochSnapshot := make(map[uint64]*EpochKeyMaterial, len(m.session.EpochKeys))
		for id, mat := range m.session.EpochKeys {
			epochSnapshot[id] = mat
		}

		var wg sync.WaitGroup
		workers := workerCount(len(toDownload))
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					mf := toDownload[idx]
					plain, cipherBytes, err := downloadAndDecryptFile(ctx, m.backend, epochSnapshot, mf)
					results[idx] = dlResult{mf: mf, plain: plain, bytes: cipherBytes, err: err}
				}
			}()
		}
		wg.Wait()

		for _, r := range results {
			if r.err != nil {
				return nil, r.err
			}
			targetPath := filepath.Join(m.userRoot, filepath.FromSlash(r.mf.RelPath))
			if !compat.IsPathUnderParent(m.userRoot, targetPath) {
				return nil, fmt.Errorf("sync: unsafe remote file path %q", r.mf.RelPath)
			}
			if lf, exists := localFiles[r.mf.RelPath]; exists && lf.SHA256 != r.mf.SHA256 {
				baseRec, hadBase := m.state.BaseFiles[r.mf.RelPath]
				if !hadBase || lf.SHA256 != baseRec.SHA256 {
					if localBytes, readErr := os.ReadFile(targetPath); readErr == nil {
						_ = writeConflictCopy(targetPath, localBytes, safePerm(lf.Mode, lf.Domain))
						stats.Conflicts = append(stats.Conflicts, r.mf.RelPath)
					}
				}
			}
			if err := compat.WriteFileAtomic(targetPath, r.plain, safePerm(r.mf.Mode, r.mf.Domain)); err != nil {
				return nil, fmt.Errorf("sync: write %q: %w", r.mf.RelPath, err)
			}
			stats.Downloaded++
			stats.BytesDownloaded += r.bytes
		}
	}

	// Apply remote deletions locally.
	for _, rel := range deleteLocal {
		targetPath := filepath.Join(m.userRoot, filepath.FromSlash(rel))
		if compat.IsPathUnderParent(m.userRoot, targetPath) {
			if err := os.Remove(targetPath); err == nil {
				stats.Deleted++
			}
		}
	}

	// Execute uploads concurrently.
	if len(toUpload) > 0 {
		epochMat, err := m.session.currentEpochMaterial()
		if err != nil {
			return nil, err
		}
		type upResult struct {
			mf    ManifestFile
			bytes int64
			err   error
		}
		results := make([]upResult, len(toUpload))
		jobs := make(chan int, len(toUpload))
		for i := range toUpload {
			jobs <- i
		}
		close(jobs)

		var wg sync.WaitGroup
		workers := workerCount(len(toUpload))
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					sf := toUpload[idx]
					rawData, err := os.ReadFile(sf.FullPath)
					if err != nil {
						results[idx].err = fmt.Errorf("sync: read %q: %w", sf.RelPath, err)
						continue
					}
					mf, cipherBytes, err := encryptAndUploadFile(ctx, m.backend, epochMat, sf, rawData)
					results[idx] = upResult{mf: mf, bytes: cipherBytes, err: err}
				}
			}()
		}
		wg.Wait()

		for _, r := range results {
			if r.err != nil {
				return nil, r.err
			}
			nextFiles[r.mf.RelPath] = r.mf
			stats.Uploaded++
			stats.BytesUploaded += r.bytes
		}
	}

	newSeq := remoteManifest.Seq
	if m.state.LastSeenSeq > newSeq {
		newSeq = m.state.LastSeenSeq
	}
	if remoteMutate || !hasRemote {
		newSeq++
		newManifest := &ManifestPayload{
			Version:   ProtocolVersion,
			VaultID:   m.session.VaultID,
			EpochID:   m.session.CurrentEpoch,
			Seq:       newSeq,
			UpdatedAt: time.Now().UTC(),
			Files:     nextFiles,
			Deleted:   nextDeleted,
		}
		if err := m.uploadManifestLocked(ctx, m.session, newManifest); err != nil {
			return nil, err
		}
		deleteOrphanedBlobs(ctx, m.backend, remoteManifest.Files, nextFiles)
	}

	m.remoteHealthy = true
	m.state.LastSeenSeq = newSeq
	m.state.CurrentEpoch = m.session.CurrentEpoch
	m.state.LastSyncAt = time.Now().UTC()
	m.state.BaseFiles = buildBaseRecords(nextFiles, m.cfg.IncludeSecrets)
	if err := m.persistLocked(); err != nil {
		return nil, err
	}

	stats.Sequence = newSeq
	stats.DurationMs = time.Since(start).Milliseconds()
	return stats, nil
}

// RotateEpoch heals the vault against key compromise by advancing the one-way HKDF ratchet
// with fresh OS CSPRNG entropy, ephemeral X25519 ECDH, and NIST FIPS 203 ML-KEM-768 encapsulation.
// When purgePrior is true (Strict Forward-Secret Snapshot Archival Mode), all live remote files
// are re-encrypted under the new epoch and all prior epoch keys are permanently purged and zeroized.
func (m *Manager) RotateEpoch(ctx context.Context, purgePrior bool) (SyncStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rotateEpochLocked(ctx, purgePrior)
}

func (m *Manager) rotateEpochLocked(ctx context.Context, purgePrior bool) (SyncStatus, error) {
	if m.session == nil {
		return m.statusLocked(), ErrVaultLocked
	}
	remoteManifest, hasRemote, err := m.fetchVerifiedManifestLocked(ctx)
	if err != nil {
		return m.statusLocked(), err
	}

	// Stage the next session state on copies so a mid-rotation remote I/O failure
	// cannot leave the in-memory VaultSession diverged from remote storage.
	newEpochID := m.session.CurrentEpoch + 1
	stagedChainKey := append([]byte(nil), m.session.ChainKey...)
	newEpochMat, healRec, err := HealEpochHybridPQ(
		newEpochID,
		stagedChainKey,
		m.session.SecretsDomainKey,
		m.session.X25519PrivKey,
		m.session.MLKEM768PrivKey,
	)
	if err != nil {
		Zeroize(stagedChainKey)
		return m.statusLocked(), err
	}

	nextX25519 := m.session.X25519PrivKey
	nextX25519Pub := m.session.X25519PubKey
	nextMLKEM := m.session.MLKEM768PrivKey
	nextMLKEMSeed := m.session.MLKEM768Seed
	nextMLKEMPub := m.session.MLKEM768PubKey
	rotatedPQKeys := false

	if purgePrior {
		// Rotate long-term Hybrid PQ encapsulation keypair so a prior PQ private key leak
		// cannot decapsulate future heal ciphertexts.
		genX25519, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			Zeroize(stagedChainKey)
			newEpochMat.Zeroize()
			return m.statusLocked(), fmt.Errorf("sync: rotate X25519 keypair: %w", err)
		}
		genMLKEM, err := mlkem.GenerateKey768()
		if err != nil {
			Zeroize(stagedChainKey)
			newEpochMat.Zeroize()
			return m.statusLocked(), fmt.Errorf("sync: rotate ML-KEM-768 keypair: %w", err)
		}
		nextX25519 = genX25519
		nextX25519Pub = genX25519.PublicKey().Bytes()
		nextMLKEM = genMLKEM
		nextMLKEMSeed = genMLKEM.Bytes()
		nextMLKEMPub = genMLKEM.EncapsulationKey().Bytes()
		rotatedPQKeys = true
	}

	stagedEpochKeys := make(map[uint64]*EpochKeyMaterial, len(m.session.EpochKeys)+1)
	for id, mat := range m.session.EpochKeys {
		stagedEpochKeys[id] = mat
	}
	stagedEpochKeys[newEpochID] = newEpochMat

	stagedSession := &VaultSession{
		VaultID:          m.session.VaultID,
		Salt:             m.session.Salt,
		Argon2:           m.session.Argon2,
		RootKey:          m.session.RootKey,
		SecretsDomainKey: m.session.SecretsDomainKey,
		SignPubKey:       m.session.SignPubKey,
		SignPrivKey:      m.session.SignPrivKey,
		X25519PrivKey:    nextX25519,
		X25519PubKey:     nextX25519Pub,
		MLKEM768PrivKey:  nextMLKEM,
		MLKEM768Seed:     nextMLKEMSeed,
		MLKEM768PubKey:   nextMLKEMPub,
		CurrentEpoch:     newEpochID,
		ChainKey:         stagedChainKey,
		EpochKeys:        stagedEpochKeys,
		LastHealRecord:   healRec,
	}

	rollbackStaged := func() {
		Zeroize(stagedChainKey)
		newEpochMat.Zeroize()
		if rotatedPQKeys {
			Zeroize(nextMLKEMSeed)
		}
	}

	if purgePrior {
		var oldFiles map[string]ManifestFile
		nextFiles := make(map[string]ManifestFile)
		var nextDeleted map[string]time.Time
		newSeq := m.state.LastSeenSeq
		if hasRemote {
			oldFiles = remoteManifest.Files
			nextDeleted = remoteManifest.Deleted
			if remoteManifest.Seq > newSeq {
				newSeq = remoteManifest.Seq
			}
			// Re-encrypt every live file under the new epoch before purging old epoch keys.
			for rel, mf := range remoteManifest.Files {
				plain, _, err := downloadAndDecryptFile(ctx, m.backend, m.session.EpochKeys, mf)
				if err != nil {
					rollbackStaged()
					return m.statusLocked(), fmt.Errorf("sync: re-seal %q during purge rotation: %w", rel, err)
				}
				sf := scannedFile{
					RelPath: mf.RelPath,
					Size:    mf.Size,
					SHA256:  mf.SHA256,
					ModTime: mf.ModTime,
					Mode:    mf.Mode,
					Domain:  mf.Domain,
				}
				reSealed, _, err := encryptAndUploadFile(ctx, m.backend, newEpochMat, sf, plain)
				Zeroize(plain)
				if err != nil {
					rollbackStaged()
					return m.statusLocked(), fmt.Errorf("sync: re-upload %q during purge rotation: %w", rel, err)
				}
				nextFiles[rel] = reSealed
			}
		}

		// Commit the re-sealed manifest under the new epoch first.
		newSeq++
		newManifest := &ManifestPayload{
			Version:   ProtocolVersion,
			VaultID:   stagedSession.VaultID,
			EpochID:   newEpochID,
			Seq:       newSeq,
			UpdatedAt: time.Now().UTC(),
			Files:     nextFiles,
			Deleted:   nextDeleted,
		}
		if err := m.uploadManifestLocked(ctx, stagedSession, newManifest); err != nil {
			rollbackStaged()
			return m.statusLocked(), err
		}

		// Build purged epoch key map containing only the new epoch.
		stagedSession.EpochKeys = map[uint64]*EpochKeyMaterial{newEpochID: newEpochMat}

		// Upload purged VaultHeader containing only the new epoch key.
		if err := m.uploadHeaderLocked(ctx, stagedSession); err != nil {
			rollbackStaged()
			return m.statusLocked(), err
		}

		// Remote writes succeeded: permanently zeroize prior epoch keys and commit to m.session.
		for id, mat := range m.session.EpochKeys {
			if id < newEpochID {
				mat.Zeroize()
				delete(m.session.EpochKeys, id)
			}
		}
		if rotatedPQKeys {
			Zeroize(m.session.MLKEM768Seed)
		}
		Zeroize(m.session.ChainKey)
		m.session.ChainKey = stagedChainKey
		m.session.X25519PrivKey = nextX25519
		m.session.X25519PubKey = nextX25519Pub
		m.session.MLKEM768PrivKey = nextMLKEM
		m.session.MLKEM768Seed = nextMLKEMSeed
		m.session.MLKEM768PubKey = nextMLKEMPub
		m.session.CurrentEpoch = newEpochID
		m.session.LastHealRecord = healRec
		m.session.EpochKeys = map[uint64]*EpochKeyMaterial{newEpochID: newEpochMat}

		// Delete old-epoch encrypted blobs from remote storage.
		if oldFiles != nil {
			deleteOrphanedBlobs(ctx, m.backend, oldFiles, nextFiles)
		}
		m.state.LastSeenSeq = newSeq
		m.state.BaseFiles = buildBaseRecords(nextFiles, m.cfg.IncludeSecrets)
	} else {
		// Upload updated header first so peer devices can read the new epoch key before seeing the manifest.
		if err := m.uploadHeaderLocked(ctx, stagedSession); err != nil {
			rollbackStaged()
			return m.statusLocked(), err
		}
		if hasRemote {
			newSeq := remoteManifest.Seq
			if m.state.LastSeenSeq > newSeq {
				newSeq = m.state.LastSeenSeq
			}
			newSeq++
			reSealedManifest := &ManifestPayload{
				Version:   ProtocolVersion,
				VaultID:   stagedSession.VaultID,
				EpochID:   newEpochID,
				Seq:       newSeq,
				UpdatedAt: time.Now().UTC(),
				Files:     remoteManifest.Files,
				Deleted:   remoteManifest.Deleted,
			}
			if err := m.uploadManifestLocked(ctx, stagedSession, reSealedManifest); err != nil {
				rollbackStaged()
				return m.statusLocked(), err
			}
			m.state.LastSeenSeq = newSeq
		}
		Zeroize(m.session.ChainKey)
		m.session.ChainKey = stagedChainKey
		m.session.EpochKeys[newEpochID] = newEpochMat
		m.session.CurrentEpoch = newEpochID
		m.session.LastHealRecord = healRec
	}

	m.remoteHealthy = true
	m.state.CurrentEpoch = newEpochID
	if err := m.persistLocked(); err != nil {
		return m.statusLocked(), err
	}
	return m.statusLocked(), nil
}

// AuditSecurity inspects local cryptographic configuration and live remote objects to produce
// a verifiable security posture report.
func (m *Manager) AuditSecurity(ctx context.Context) (map[string]any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	params := activeArgon2Params()
	if m.session != nil {
		params = m.session.Argon2
	}

	remoteHealthy := false
	remoteObjects := 0
	allBlinded := true
	allPadmeCompliant := true
	unblindedKeys := []string{}
	minChunkCipherSize := int64(chunkHeaderSize + PadmeMinBucket + chacha20poly1305.Overhead)

	if m.configured && m.backend != nil {
		if err := m.backend.CheckHealth(ctx); err == nil {
			remoteHealthy = true
			if objs, listErr := m.backend.List(ctx, ""); listErr == nil {
				remoteObjects = len(objs)
				for _, obj := range objs {
					if obj.Key == RemoteHeaderKey || obj.Key == RemoteManifestKey {
						continue
					}
					if !blindedObjectKeyPattern.MatchString(obj.Key) {
						allBlinded = false
						unblindedKeys = append(unblindedKeys, obj.Key)
					}
					if obj.Size > 0 && obj.Size < minChunkCipherSize {
						allPadmeCompliant = false
					}
				}
			}
		}
	}
	m.remoteHealthy = remoteHealthy

	epochKeysRetained := 0
	var lastHealEpoch uint64
	if m.session != nil {
		epochKeysRetained = len(m.session.EpochKeys)
		if m.session.LastHealRecord != nil {
			lastHealEpoch = m.session.LastHealRecord.EpochID
		}
	}

	status := m.statusLocked()
	report := map[string]any{
		"configured":                   status.Configured,
		"unlocked":                     status.Unlocked,
		"provider":                     status.Provider,
		"vault_id":                     status.VaultID,
		"protocol_version":             ProtocolVersion,
		"kdf":                          "Argon2id",
		"argon2_memory_kib":            params.Memory,
		"argon2_time":                  params.Time,
		"argon2_threads":               params.Threads,
		"dual_factor_root_key":         true,
		"aead_cipher":                  "XChaCha20-Poly1305",
		"per_chunk_unique_dek":         true,
		"length_hiding":                fmt.Sprintf("Padme (min %d bytes)", PadmeMinBucket),
		"post_quantum_kem":             "ML-KEM-768 (NIST FIPS 203) + X25519 Hybrid",
		"forward_secrecy":              "One-Way HKDF-SHA256 Ratchet",
		"manifest_signature":           "Ed25519",
		"anti_rollback_seq":            status.Sequence,
		"current_epoch":                status.CurrentEpoch,
		"last_pq_heal_epoch":           lastHealEpoch,
		"active_epoch_keys_retained":   epochKeysRetained,
		"pinned_sign_key_fingerprint":  status.PinnedSignKeyFingerprint,
		"secrets_excluded_by_default":  !m.cfg.IncludeSecrets,
		"secrets_include_enabled":      m.cfg.IncludeSecrets,
		"secrets_domain_separation":    hkdfInfoSecretsDom,
		"remote_healthy":               remoteHealthy,
		"remote_object_count":          remoteObjects,
		"remote_filenames_blinded":     allBlinded,
		"remote_padme_sizes_compliant": allPadmeCompliant,
		"unblinded_remote_keys":        unblindedKeys,
	}
	return report, nil
}
