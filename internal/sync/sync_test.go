package sync

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

func useFastTestKDF(t *testing.T) {
	t.Helper()
	prev := testArgon2Override.Swap(&Argon2Params{
		Time:    1,
		Memory:  1024, // 1 MiB for rapid unit tests
		Threads: 1,
		KeyLen:  32,
	})
	t.Cleanup(func() {
		testArgon2Override.Store(prev)
	})
}

func writeTestFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func readTestFile(t *testing.T, root, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return data
}

func TestDualFactorRootKeyIsolation(t *testing.T) {
	// First verify production Argon2id parameters default to 64 MiB / 3 iterations when override is nil.
	testArgon2Override.Store(nil)
	prodParams := activeArgon2Params()
	if prodParams.Memory != 64*1024 || prodParams.Time != 3 || prodParams.Threads != 4 || prodParams.KeyLen != 32 {
		t.Fatalf("unexpected production Argon2id params: %+v", prodParams)
	}
	if err := validateArgon2Params(Argon2Params{Time: 1, Memory: 1024, Threads: 1, KeyLen: 32}); err == nil {
		t.Fatalf("expected production validateArgon2Params to reject weak KDF parameters")
	}

	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	device1Dir := t.TempDir()
	device2Dir := t.TempDir()

	m1 := NewManager(device1Dir)
	if err := m1.Configure(SyncConfig{
		Provider: "local",
		Local:    &LocalConfig{RootDir: remoteDir},
	}); err != nil {
		t.Fatalf("Configure device1: %v", err)
	}

	const passphrase = "correct-horse-battery-staple-voidwaifu"
	recoveryKey, status, err := m1.InitVault(ctx, passphrase)
	if err != nil {
		t.Fatalf("InitVault: %v", err)
	}
	if !strings.HasPrefix(recoveryKey, "vwk1-") {
		t.Fatalf("unexpected recovery key format: %q", recoveryKey)
	}
	if !status.Unlocked || status.CurrentEpoch != 1 || !status.PostQuantum || !status.ForwardSecrecy {
		t.Fatalf("unexpected init status: %+v", status)
	}
	m1.Lock()
	if m1.Status().Unlocked {
		t.Fatalf("expected vault to be locked after Lock()")
	}

	// Verify local config never persists plaintext passphrase or recovery key.
	cfgDisk, err := os.ReadFile(filepath.Join(device1Dir, localConfigFilename))
	if err != nil {
		t.Fatalf("read local config: %v", err)
	}
	if bytes.Contains(cfgDisk, []byte(passphrase)) || bytes.Contains(cfgDisk, []byte(recoveryKey)) {
		t.Fatalf("plaintext passphrase or recovery key leaked into local config file")
	}

	m2 := NewManager(device2Dir)
	if err := m2.Configure(SyncConfig{
		Provider: "local",
		Local:    &LocalConfig{RootDir: remoteDir},
	}); err != nil {
		t.Fatalf("Configure device2: %v", err)
	}

	// 1. Wrong passphrase with right recovery key MUST fail.
	if _, err := m2.Unlock(ctx, "wrong-passphrase", recoveryKey); !errors.Is(err, ErrInvalidPassphraseOrKey) {
		t.Fatalf("wrong passphrase expected ErrInvalidPassphraseOrKey, got: %v", err)
	}

	// 2. Right passphrase with wrong recovery key MUST fail.
	wrongRecoveryKey, _, err := GenerateRecoveryKey()
	if err != nil {
		t.Fatalf("GenerateRecoveryKey: %v", err)
	}
	if _, err := m2.Unlock(ctx, passphrase, wrongRecoveryKey); !errors.Is(err, ErrInvalidPassphraseOrKey) {
		t.Fatalf("wrong recovery key expected ErrInvalidPassphraseOrKey, got: %v", err)
	}

	// 3. Malformed recovery key MUST fail with ErrInvalidRecoveryKey.
	if _, err := m2.Unlock(ctx, passphrase, "not-a-valid-key"); !errors.Is(err, ErrInvalidRecoveryKey) {
		t.Fatalf("malformed recovery key expected ErrInvalidRecoveryKey, got: %v", err)
	}

	// 4. Both right (case/whitespace tolerant) MUST succeed.
	unlockStatus, err := m2.Unlock(ctx, passphrase, "  "+strings.ToUpper(recoveryKey)+"  ")
	if err != nil {
		t.Fatalf("expected valid dual-factor unlock to succeed, got: %v", err)
	}
	if !unlockStatus.Unlocked || unlockStatus.VaultID != status.VaultID {
		t.Fatalf("unexpected unlocked status: %+v", unlockStatus)
	}
}

func TestForwardSecrecyRatchetIrreversible(t *testing.T) {
	useFastTestKDF(t)

	// Part A: Direct one-way HKDF ratchet test across epochs 1 -> 2 -> 3.
	chainKey, err := randomBytes(32)
	if err != nil {
		t.Fatal(err)
	}
	secretsDomKey, err := randomBytes(32)
	if err != nil {
		t.Fatal(err)
	}

	epoch1, err := AdvanceOneWayRatchet(1, chainKey, secretsDomKey)
	if err != nil {
		t.Fatal(err)
	}
	blobID, _ := randomBytes(16)
	secretPlain := []byte("historical epoch-1 confidential chat log")
	epoch1Blob, err := EncryptChunk(epoch1.EpochKEK, DomainGeneral, 1, blobID, 0, "chats/Seraphina/chat1.jsonl", secretPlain)
	if err != nil {
		t.Fatalf("EncryptChunk epoch 1: %v", err)
	}

	epoch2, err := AdvanceOneWayRatchet(2, chainKey, secretsDomKey)
	if err != nil {
		t.Fatal(err)
	}
	epoch3, err := AdvanceOneWayRatchet(3, chainKey, secretsDomKey)
	if err != nil {
		t.Fatal(err)
	}
	leakedEpoch3ChainKey := append([]byte(nil), chainKey...)

	if bytes.Equal(epoch1.EpochKEK, epoch2.EpochKEK) || bytes.Equal(epoch1.EpochKEK, epoch3.EpochKEK) {
		t.Fatalf("epoch KEKs must be distinct across ratchet steps")
	}

	// Attacker stealing Epoch 3's live ChainKey and Epoch3KEK cannot decrypt Epoch 1 ciphertext.
	if _, err := DecryptChunk(epoch3.EpochKEK, DomainGeneral, 1, blobID, 0, "chats/Seraphina/chat1.jsonl", epoch1Blob); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("Epoch 3 KEK unexpectedly decrypted Epoch 1 blob: %v", err)
	}
	if _, err := DecryptChunk(leakedEpoch3ChainKey, DomainGeneral, 1, blobID, 0, "chats/Seraphina/chat1.jsonl", epoch1Blob); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("Epoch 3 ChainKey unexpectedly decrypted Epoch 1 blob: %v", err)
	}

	// Even attempting to re-derive using leaked Epoch 3 ChainKey + Epoch 1's salt fails completely.
	forgedChain := append([]byte(nil), leakedEpoch3ChainKey...)
	forgedEpoch, err := AdvanceOneWayRatchet(1, forgedChain, secretsDomKey)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(forgedEpoch.EpochKEK, epoch1.EpochKEK) {
		t.Fatalf("ratchet was reversed from Epoch 3 ChainKey")
	}

	// Part B: Strict Forward-Secret Snapshot Archival Mode (RotateEpoch with purgePrior=true).
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "forward-secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dev1, "chats/old-chat.jsonl", []byte(`{"mes":"captured in epoch 1"}`))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Adversary records Epoch 1 ciphertext blob and manifest from remote before rotation.
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	oldObjs, err := b.List(ctx, "objects/")
	if err != nil || len(oldObjs) != 1 {
		t.Fatalf("expected 1 epoch-1 object, got %d (err=%v)", len(oldObjs), err)
	}
	capturedEpoch1Blob, err := b.Get(ctx, oldObjs[0].Key)
	if err != nil {
		t.Fatal(err)
	}

	// Rotate with purgePrior=true: re-seals active head under Epoch 2 and permanently drops Epoch 1 keys.
	rotStatus, err := m1.RotateEpoch(ctx, true)
	if err != nil {
		t.Fatalf("RotateEpoch(purgePrior=true): %v", err)
	}
	if rotStatus.CurrentEpoch != 2 {
		t.Fatalf("expected epoch 2 after purge rotation, got %d", rotStatus.CurrentEpoch)
	}

	// Even a future attacker who compromises RootKey + updated vault.vwheader cannot recover Epoch 1 keys.
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "forward-secret-pass", recKey); err != nil {
		t.Fatalf("Unlock after purge rotation: %v", err)
	}
	m2.mu.Lock()
	retainedCount := len(m2.session.EpochKeys)
	_, hasEpoch1 := m2.session.EpochKeys[1]
	epoch2KEK := append([]byte(nil), m2.session.EpochKeys[2].EpochKEK...)
	m2.mu.Unlock()
	if retainedCount != 1 || hasEpoch1 {
		t.Fatalf("expected Epoch 1 key to be purged; retained=%d hasEpoch1=%v", retainedCount, hasEpoch1)
	}

	// Attempting to decrypt captured Epoch 1 blob using Epoch 2 key fails.
	capturedBlobID := capturedEpoch1Blob[18:34]
	if _, err := DecryptChunk(epoch2KEK, DomainGeneral, 1, capturedBlobID, 0, "chats/old-chat.jsonl", capturedEpoch1Blob); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("expected captured epoch-1 blob decryption with epoch-2 key to fail, got: %v", err)
	}

	// Active head data is still intact and recoverable under Epoch 2!
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatalf("Pull after purge rotation: %v", err)
	}
	if got := string(readTestFile(t, dev2, "chats/old-chat.jsonl")); got != `{"mes":"captured in epoch 1"}` {
		t.Fatalf("unexpected recovered content: %q", got)
	}
}

func TestPostCompromiseEpochHeal(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "pcs-heal-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dev1, "characters/epoch1.txt", []byte("epoch 1 data"))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate compromise of Epoch 1's live KEK and live ChainKey.
	m1.mu.Lock()
	leakedEpoch1KEK := append([]byte(nil), m1.session.EpochKeys[1].EpochKEK...)
	leakedEpoch1ChainKey := append([]byte(nil), m1.session.ChainKey...)
	m1.mu.Unlock()

	// RotateEpoch performs Hybrid Post-Quantum heal (X25519 + ML-KEM-768 + fresh CSPRNG entropy).
	rotStatus, err := m1.RotateEpoch(ctx, false)
	if err != nil {
		t.Fatalf("RotateEpoch: %v", err)
	}
	if rotStatus.CurrentEpoch != 2 {
		t.Fatalf("expected epoch 2, got %d", rotStatus.CurrentEpoch)
	}

	// Push new secret file encrypted under healed Epoch 2.
	writeTestFile(t, dev1, "characters/epoch2-secret.txt", []byte("post-compromise healed secret"))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify Hybrid PQ heal artifacts exist in VaultHeader.
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	hdrRaw, err := b.Get(ctx, RemoteHeaderKey)
	if err != nil {
		t.Fatal(err)
	}
	var hdr VaultHeader
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		t.Fatal(err)
	}
	if hdr.LastHealRecord == nil || hdr.LastHealRecord.EpochID != 2 {
		t.Fatalf("missing PQ heal record for epoch 2")
	}
	if len(hdr.LastHealRecord.EphemeralX25519Pub) != 32 {
		t.Fatalf("invalid ephemeral X25519 pubkey size: %d", len(hdr.LastHealRecord.EphemeralX25519Pub))
	}
	if len(hdr.LastHealRecord.MLKEM768Ciphertext) != mlkem.CiphertextSize768 {
		t.Fatalf("invalid ML-KEM-768 ciphertext size: got %d want %d", len(hdr.LastHealRecord.MLKEM768Ciphertext), mlkem.CiphertextSize768)
	}

	// Verify leaked Epoch 1 KEK cannot open the Epoch 2 manifest or decrypt Epoch 2 chunks.
	manRaw, err := b.Get(ctx, RemoteManifestKey)
	if err != nil {
		t.Fatal(err)
	}
	var signedMan SignedManifest
	if err := json.Unmarshal(manRaw, &signedMan); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenManifest(&signedMan, leakedEpoch1KEK); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("leaked Epoch 1 KEK unexpectedly opened Epoch 2 manifest: %v", err)
	}

	// Even if attacker tries advancing leaked Epoch 1 ChainKey, it cannot match healed Epoch 2 KEK.
	m1.mu.Lock()
	realEpoch2KEK := append([]byte(nil), m1.session.EpochKeys[2].EpochKEK...)
	m1.mu.Unlock()
	if bytes.Equal(leakedEpoch1KEK, realEpoch2KEK) || bytes.Equal(leakedEpoch1ChainKey, realEpoch2KEK) {
		t.Fatalf("epoch 2 key collided with leaked epoch 1 material")
	}

	// Locate Epoch 2 chunk blob and verify leaked Epoch 1 KEK fails to decrypt it.
	validPayload, err := OpenManifest(&signedMan, realEpoch2KEK)
	if err != nil {
		t.Fatalf("OpenManifest with real epoch 2 KEK: %v", err)
	}
	f2 := validPayload.Files["characters/epoch2-secret.txt"]
	f2Blob, err := b.Get(ctx, f2.Chunks[0].RemoteKey)
	if err != nil {
		t.Fatal(err)
	}
	f2BlobID, _ := hex.DecodeString(f2.Chunks[0].BlobID)
	if _, err := DecryptChunk(leakedEpoch1KEK, DomainGeneral, 2, f2BlobID, 0, f2.RelPath, f2Blob); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("leaked Epoch 1 KEK unexpectedly decrypted Epoch 2 chunk: %v", err)
	}

	// Verify a legitimate second device unlocks and pulls both Epoch 1 and Epoch 2 files cleanly.
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "pcs-heal-passphrase", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if string(readTestFile(t, dev2, "characters/epoch1.txt")) != "epoch 1 data" {
		t.Fatalf("epoch 1 file mismatch on device 2")
	}
	if string(readTestFile(t, dev2, "characters/epoch2-secret.txt")) != "post-compromise healed secret" {
		t.Fatalf("epoch 2 file mismatch on device 2")
	}
}

func TestAEADTampersAndCrossFileSwapRejected(t *testing.T) {
	kek, _ := randomBytes(32)
	blobID0, _ := randomBytes(16)
	blobID1, _ := randomBytes(16)

	plain0 := []byte("Alice character card secret persona data")
	plain1 := []byte("Alice second chunk payload")

	enc0, err := EncryptChunk(kek, DomainGeneral, 1, blobID0, 0, "characters/Alice.png", plain0)
	if err != nil {
		t.Fatal(err)
	}
	enc1, err := EncryptChunk(kek, DomainGeneral, 1, blobID1, 1, "characters/Alice.png", plain1)
	if err != nil {
		t.Fatal(err)
	}

	// Sanity check: unmodified decrypt succeeds.
	got, err := DecryptChunk(kek, DomainGeneral, 1, blobID0, 0, "characters/Alice.png", enc0)
	if err != nil || !bytes.Equal(got, plain0) {
		t.Fatalf("valid DecryptChunk failed: err=%v", err)
	}

	// 1. Single-bit flip in wrapped DEK, wrap nonce, chunk nonce, and chunk ciphertext body MUST fail.
	flipOffsets := []int{
		40,              // inside WrappedDEKNonce
		70,              // inside WrappedDEK
		112,             // inside ChunkNonce
		chunkHeaderSize, // first byte of ciphertext
		len(enc0) - 1,   // last byte of Poly1305 tag
	}
	for _, off := range flipOffsets {
		tampered := append([]byte(nil), enc0...)
		tampered[off] ^= 0x01
		if _, err := DecryptChunk(kek, DomainGeneral, 1, blobID0, 0, "characters/Alice.png", tampered); !errors.Is(err, ErrAuthenticationFailed) {
			t.Fatalf("bit flip at offset %d was not rejected with ErrAuthenticationFailed (got %v)", off, err)
		}
	}

	// 2. Cross-file ciphertext swap (AAD logicalPathHash mismatch) MUST fail.
	if _, err := DecryptChunk(kek, DomainGeneral, 1, blobID0, 0, "characters/Bob.png", enc0); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("cross-file swap was not rejected: %v", err)
	}

	// 3. Chunk reordering (chunkIndex mismatch) MUST fail.
	if _, err := DecryptChunk(kek, DomainGeneral, 1, blobID1, 0, "characters/Alice.png", enc1); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("chunk reorder was not rejected: %v", err)
	}

	// 4. Truncation MUST fail.
	if _, err := DecryptChunk(kek, DomainGeneral, 1, blobID0, 0, "characters/Alice.png", enc0[:len(enc0)-10]); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("truncated blob was not rejected: %v", err)
	}

	// 5. Padmé length / padding tampering MUST fail.
	padded, err := PadmePad([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	badPad := append([]byte(nil), padded...)
	badPad[len(badPad)-1] = 0xFF
	if _, err := PadmeUnpad(badPad); !errors.Is(err, ErrTamperedData) {
		t.Fatalf("non-zero Padme padding byte was not rejected: %v", err)
	}
	if _, err := PadmeUnpad(padded[:len(padded)-1]); !errors.Is(err, ErrTamperedData) {
		t.Fatalf("wrong Padme bucket length was not rejected: %v", err)
	}
}

func TestBlindFilenamesAndPadmeLengthHiding(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "blind-padme-pass")
	if err != nil {
		t.Fatal(err)
	}

	// Small files of different exact sizes (17 B, 313 B, 2048 B, 4092 B) should all Padmé-pad to identical 4096 B bucket!
	writeTestFile(t, dev1, "characters/Seraphina.png", bytes.Repeat([]byte("S"), 17))
	writeTestFile(t, dev1, "chats/Seraphina/secret-chat.jsonl", bytes.Repeat([]byte("C"), 313))
	writeTestFile(t, dev1, "worlds/ForbiddenLore.json", bytes.Repeat([]byte("W"), 2048))
	writeTestFile(t, dev1, "settings.json", bytes.Repeat([]byte("X"), 4092))

	// Multi-chunk file (> 256 KiB) to verify chunking & reassembly.
	largePayload := make([]byte, 310*1024)
	for i := range largePayload {
		largePayload[i] = byte((i*31 + 7) % 251)
	}
	writeTestFile(t, dev1, "backgrounds/starlight-hall.png", largePayload)

	// Volatile cache & temp files that MUST be excluded automatically.
	writeTestFile(t, dev1, "thumbnails/Seraphina.jpg", []byte("cached thumb"))
	writeTestFile(t, dev1, "temp.tmp", []byte("temporary"))
	writeTestFile(t, dev1, ".vw-tmp-1234", []byte("atomic temp"))

	stats, err := m1.Push(ctx)
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if stats.Uploaded != 5 {
		t.Fatalf("expected 5 uploaded files (excluding cache/tmp), got %d", stats.Uploaded)
	}

	// Inspect every remote object on disk: ZERO plaintext filenames, ZERO plaintext content!
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	objs, err := b.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	forbiddenSubstrings := []string{"Seraphina", "secret-chat", "ForbiddenLore", "settings", "starlight", "thumbnails"}
	expectedMinBucketBlobSize := int64(chunkHeaderSize + PadmeMinBucket + chacha20poly1305.Overhead)
	minBucketCount := 0

	for _, obj := range objs {
		for _, bad := range forbiddenSubstrings {
			if strings.Contains(strings.ToLower(obj.Key), strings.ToLower(bad)) {
				t.Fatalf("plaintext filename leaked in remote key: %q", obj.Key)
			}
		}
		raw, err := b.Get(ctx, obj.Key)
		if err != nil {
			t.Fatal(err)
		}
		if obj.Key != RemoteHeaderKey {
			for _, bad := range forbiddenSubstrings {
				if bytes.Contains(bytes.ToLower(raw), bytes.ToLower([]byte(bad))) {
					t.Fatalf("plaintext string %q leaked in remote object %q", bad, obj.Key)
				}
			}
		}
		if strings.HasPrefix(obj.Key, "objects/") {
			if !blindedObjectKeyPattern.MatchString(obj.Key) {
				t.Fatalf("remote object key not blinded: %q", obj.Key)
			}
			if obj.Size < expectedMinBucketBlobSize {
				t.Fatalf("object %q size %d below Padme minimum bucket size %d", obj.Key, obj.Size, expectedMinBucketBlobSize)
			}
			if obj.Size == expectedMinBucketBlobSize {
				minBucketCount++
			}
		}
	}
	// All 4 distinct small files (17B, 313B, 2048B, 4092B) must map to the exact same padded blob size!
	if minBucketCount != 4 {
		t.Fatalf("expected 4 small files to share identical Padme 4KiB bucket size %d, found %d", expectedMinBucketBlobSize, minBucketCount)
	}

	// AuditSecurity must verify blinded filenames and Padmé compliance.
	audit, err := m1.AuditSecurity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if audit["remote_filenames_blinded"] != true || audit["remote_padme_sizes_compliant"] != true || audit["remote_healthy"] != true {
		t.Fatalf("unexpected AuditSecurity report: %+v", audit)
	}

	// Pull onto a fresh device and verify byte-identical recovery (and absence of excluded files).
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "blind-padme-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readTestFile(t, dev2, "backgrounds/starlight-hall.png"), largePayload) {
		t.Fatalf("multi-chunk large file did not recover byte-identically")
	}
	if _, err := os.Stat(filepath.Join(dev2, "thumbnails/Seraphina.jpg")); !os.IsNotExist(err) {
		t.Fatalf("excluded thumbnails file should not have been synced")
	}
}

func TestEd25519AntiRollbackManifest(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "anti-rollback-pass")
	if err != nil {
		t.Fatal(err)
	}

	// Seq 1
	writeTestFile(t, dev1, "settings.json", []byte(`{"theme":"v1"}`))
	st1, err := m1.Push(ctx)
	if err != nil || st1.Sequence != 1 {
		t.Fatalf("expected push seq 1, got %+v err=%v", st1, err)
	}
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	seq1ManifestBytes, err := b.Get(ctx, RemoteManifestKey)
	if err != nil {
		t.Fatal(err)
	}

	// Seq 2
	writeTestFile(t, dev1, "settings.json", []byte(`{"theme":"v2"}`))
	st2, err := m1.Push(ctx)
	if err != nil || st2.Sequence != 2 {
		t.Fatalf("expected push seq 2, got %+v err=%v", st2, err)
	}
	seq2ManifestBytes, err := b.Get(ctx, RemoteManifestKey)
	if err != nil {
		t.Fatal(err)
	}

	// Device 2 pulls Seq 2 and pins LastSeenSeq=2 + PinnedVaultSignPubKey.
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "anti-rollback-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatalf("device2 Pull seq 2: %v", err)
	}

	// Attack 1: Compromised cloud replays valid signed Seq 1 manifest!
	if err := b.Put(ctx, RemoteManifestKey, seq1ManifestBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); !errors.Is(err, ErrRollbackDetected) {
		t.Fatalf("rollback attack was NOT rejected with ErrRollbackDetected: got %v", err)
	}

	// Attack 2: Attacker tampers with 1 byte of Seq 2 manifest ciphertext!
	var tamperedMan SignedManifest
	if err := json.Unmarshal(seq2ManifestBytes, &tamperedMan); err != nil {
		t.Fatal(err)
	}
	tamperedMan.Ciphertext[0] ^= 0x80
	tamperedRaw, _ := json.Marshal(tamperedMan)
	if err := b.Put(ctx, RemoteManifestKey, tamperedRaw); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); !errors.Is(err, ErrSignatureInvalid) {
		t.Fatalf("tampered manifest was NOT rejected with ErrSignatureInvalid: got %v", err)
	}

	// Attack 3: Attacker re-signs Seq 3 manifest with a rogue Ed25519 key!
	_, roguePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	epoch1KEK := append([]byte(nil), m2.session.EpochKeys[1].EpochKEK...)
	vaultID := m2.session.VaultID
	m2.mu.Unlock()
	rogueSigned, err := SealManifest(&ManifestPayload{
		Version: ProtocolVersion,
		VaultID: vaultID,
		EpochID: 1,
		Seq:     3,
		Files:   map[string]ManifestFile{},
	}, epoch1KEK, roguePriv)
	if err != nil {
		t.Fatal(err)
	}
	rogueRaw, _ := json.Marshal(rogueSigned)
	if err := b.Put(ctx, RemoteManifestKey, rogueRaw); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); !errors.Is(err, ErrSignatureInvalid) {
		t.Fatalf("rogue-signed manifest was NOT rejected with ErrSignatureInvalid: got %v", err)
	}
}

func TestSecretsDomainIsolation(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	// Default IncludeSecrets is false!
	if err := m1.Configure(SyncConfig{
		Provider:       "local",
		Local:          &LocalConfig{RootDir: remoteDir},
		IncludeSecrets: false,
	}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "secrets-domain-pass")
	if err != nil {
		t.Fatal(err)
	}

	secretJSON := []byte(`{"api_key_openai":"sk-live-voidwaifu-top-secret"}`)
	writeTestFile(t, dev1, "secrets.json", secretJSON)
	writeTestFile(t, dev1, "settings.json", []byte(`{"power_user":{"fast_ui_mode":true}}`))

	// 1. With IncludeSecrets=false, secrets.json MUST be excluded from cloud sync!
	st, err := m1.Push(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Uploaded != 1 {
		t.Fatalf("expected only settings.json (1 file) uploaded when IncludeSecrets=false, got %d", st.Uploaded)
	}

	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{
		Provider:       "local",
		Local:          &LocalConfig{RootDir: remoteDir},
		IncludeSecrets: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "secrets-domain-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dev2, "secrets.json")); !os.IsNotExist(err) {
		t.Fatalf("secrets.json must not exist on device 2 when excluded")
	}

	// 2. Explicitly opt in to IncludeSecrets=true on device 1.
	if err := m1.Configure(SyncConfig{
		Provider:       "local",
		Local:          &LocalConfig{RootDir: remoteDir},
		IncludeSecrets: true,
	}); err != nil {
		t.Fatal(err)
	}
	st2, err := m1.Push(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Uploaded != 1 {
		t.Fatalf("expected secrets.json (1 newly included file) uploaded, got %d", st2.Uploaded)
	}

	// Cryptographically verify that general EpochKEK CANNOT decrypt secrets.json's chunk!
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	manRaw, err := b.Get(ctx, RemoteManifestKey)
	if err != nil {
		t.Fatal(err)
	}
	var signed SignedManifest
	_ = json.Unmarshal(manRaw, &signed)

	m1.mu.Lock()
	epoch1Mat := m1.session.EpochKeys[1]
	generalKEK := append([]byte(nil), epoch1Mat.EpochKEK...)
	secretsKEK := append([]byte(nil), epoch1Mat.SecretsEpochKEK...)
	m1.mu.Unlock()

	if bytes.Equal(generalKEK, secretsKEK) {
		t.Fatalf("SecretsEpochKEK must be distinct from general EpochKEK")
	}
	payload, err := OpenManifest(&signed, generalKEK)
	if err != nil {
		t.Fatal(err)
	}
	secFile, ok := payload.Files["secrets.json"]
	if !ok || secFile.Domain != DomainSecrets {
		t.Fatalf("expected secrets.json with DomainSecrets in manifest, got %+v", secFile)
	}
	secBlob, err := b.Get(ctx, secFile.Chunks[0].RemoteKey)
	if err != nil {
		t.Fatal(err)
	}
	secBlobID, _ := hex.DecodeString(secFile.Chunks[0].BlobID)
	if _, err := DecryptChunk(generalKEK, DomainSecrets, 1, secBlobID, 0, "secrets.json", secBlob); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("general EpochKEK unexpectedly decrypted secrets.json chunk: %v", err)
	}
	decryptedSecret, err := DecryptChunk(secretsKEK, DomainSecrets, 1, secBlobID, 0, "secrets.json", secBlob)
	if err != nil || !bytes.Equal(decryptedSecret, secretJSON) {
		t.Fatalf("SecretsEpochKEK failed to decrypt secrets.json: err=%v", err)
	}

	// 3. Device 2 with IncludeSecrets=false still refuses to download secrets.json!
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dev2, "secrets.json")); !os.IsNotExist(err) {
		t.Fatalf("device 2 with IncludeSecrets=false should not materialize remote secrets.json")
	}

	// 4. Device 2 opts into IncludeSecrets=true -> pulls secrets.json cleanly with 0600 mode!
	if err := m2.Configure(SyncConfig{
		Provider:       "local",
		Local:          &LocalConfig{RootDir: remoteDir},
		IncludeSecrets: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readTestFile(t, dev2, "secrets.json"), secretJSON) {
		t.Fatalf("secrets.json content mismatch on device 2")
	}
	info, err := os.Stat(filepath.Join(dev2, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected secrets.json permissions 0600, got %o", info.Mode().Perm())
	}
}

func TestBidirectionalSyncAndConflictPreservation(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	devA := t.TempDir()
	devB := t.TempDir()

	mA := NewManager(devA)
	_ = mA.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	recKey, _, err := mA.InitVault(ctx, "three-way-sync-pass")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, devA, "presets/shared.json", []byte(`{"temp":0.7}`))
	if _, err := mA.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	mB := NewManager(devB)
	_ = mB.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	if _, err := mB.Unlock(ctx, "three-way-sync-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := mB.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Both devices concurrently edit shared.json AND create distinct new files!
	writeTestFile(t, devA, "presets/shared.json", []byte(`{"temp":0.9,"from":"A"}`))
	writeTestFile(t, devA, "worlds/world-a.json", []byte(`{"entries":{"1":"A"}}`))

	writeTestFile(t, devB, "presets/shared.json", []byte(`{"temp":0.3,"from":"B"}`))
	writeTestFile(t, devB, "worlds/world-b.json", []byte(`{"entries":{"1":"B"}}`))

	if _, err := mA.Sync(ctx); err != nil {
		t.Fatalf("devA Sync: %v", err)
	}
	statsB, err := mB.Sync(ctx)
	if err != nil {
		t.Fatalf("devB Sync: %v", err)
	}
	if len(statsB.Conflicts) != 1 || statsB.Conflicts[0] != "presets/shared.json" {
		t.Fatalf("expected conflict on presets/shared.json, got %+v", statsB.Conflicts)
	}
	// Verify conflict copy preserved devB's local version on disk!
	matches, err := filepath.Glob(filepath.Join(devB, "presets", "shared.json.sync-conflict-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 conflict backup file on devB, got %v (err=%v)", matches, err)
	}
	conflictBytes, _ := os.ReadFile(matches[0])
	if string(conflictBytes) != `{"temp":0.3,"from":"B"}` {
		t.Fatalf("conflict backup content mismatch: %q", string(conflictBytes))
	}

	// Device A runs final Sync to pull world-b.json.
	if _, err := mA.Sync(ctx); err != nil {
		t.Fatalf("devA final Sync: %v", err)
	}
	if string(readTestFile(t, devA, "worlds/world-b.json")) != `{"entries":{"1":"B"}}` {
		t.Fatalf("devA missing world-b.json")
	}
	if string(readTestFile(t, devB, "worlds/world-a.json")) != `{"entries":{"1":"A"}}` {
		t.Fatalf("devB missing world-a.json")
	}
}

func TestGoogleDriveHTTPProtocol(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()

	type mockDriveFile struct {
		ID      string
		Name    string
		Parents []string
		Space   string
		Data    []byte
		ModTime time.Time
	}

	var (
		mu             sync.Mutex
		filesByID      = make(map[string]*mockDriveFile)
		nextID         = 1
		tokenRefreshCt = 0
		validToken     = "mock-gdrive-access-token-1"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token" && r.Method == http.MethodPost:
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			grant := r.FormValue("grant_type")
			if grant == "authorization_code" {
				if r.FormValue("code") != "mock-auth-code" || r.FormValue("code_verifier") == "" {
					http.Error(w, "invalid auth code or verifier", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(OAuthTokenResponse{
					AccessToken:  validToken,
					RefreshToken: "mock-gdrive-refresh-token",
					ExpiresIn:    3600,
					TokenType:    "Bearer",
				})
				return
			}
			if grant == "refresh_token" {
				if r.FormValue("refresh_token") != "mock-gdrive-refresh-token" || r.FormValue("client_id") != "test-client-id" {
					http.Error(w, "invalid refresh credentials", http.StatusUnauthorized)
					return
				}
				mu.Lock()
				tokenRefreshCt++
				tok := fmt.Sprintf("mock-gdrive-access-token-%d", tokenRefreshCt)
				validToken = tok
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(OAuthTokenResponse{
					AccessToken: tok,
					ExpiresIn:   3600,
					TokenType:   "Bearer",
				})
				return
			}
			http.Error(w, "unsupported grant_type", http.StatusBadRequest)
			return
		}

		// Require valid Bearer token on all Drive v3 API routes.
		mu.Lock()
		expectedAuth := "Bearer " + validToken
		mu.Unlock()
		if r.Header.Get("Authorization") != expectedAuth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		switch {
		case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet:
			q := r.URL.Query().Get("q")
			space := r.URL.Query().Get("spaces")
			pageTok := r.URL.Query().Get("pageToken")

			// Extract optional exact name filter from Drive q syntax: name = '...'
			nameFilter := ""
			if idx := strings.Index(q, "name = '"); idx >= 0 {
				rest := q[idx+len("name = '"):]
				if end := strings.Index(rest, "'"); end >= 0 {
					nameFilter = rest[:end]
				}
			}

			mu.Lock()
			var matched []*mockDriveFile
			for _, f := range filesByID {
				if space != "" && f.Space != space {
					continue
				}
				if nameFilter != "" && f.Name != nameFilter {
					continue
				}
				matched = append(matched, f)
			}
			mu.Unlock()
			sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })

			// Exercise pagination cleanly with 2 items per page when listing without exact name filter.
			startIdx := 0
			if pageTok != "" {
				startIdx, _ = strconv.Atoi(pageTok)
			}
			pageLimit := len(matched)
			if nameFilter == "" && r.URL.Query().Get("pageSize") != "1" {
				pageLimit = 2
			}
			endIdx := startIdx + pageLimit
			if endIdx > len(matched) {
				endIdx = len(matched)
			}
			nextPage := ""
			if endIdx < len(matched) {
				nextPage = strconv.Itoa(endIdx)
			}
			var out []map[string]any
			if startIdx <= len(matched) {
				for _, f := range matched[startIdx:endIdx] {
					out = append(out, map[string]any{
						"id":           f.ID,
						"name":         f.Name,
						"size":         strconv.Itoa(len(f.Data)),
						"modifiedTime": f.ModTime.Format(time.RFC3339Nano),
						"md5Checksum":  fmt.Sprintf("%x", sha256.Sum256(f.Data))[:32],
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken": nextPage,
				"files":         out,
			})

		case r.URL.Path == "/upload/drive/v3/files" && r.Method == http.MethodPost:
			meta, media, err := parseMockMultipartRelated(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			name, _ := meta["name"].(string)
			var parents []string
			if rawParents, ok := meta["parents"].([]any); ok {
				for _, p := range rawParents {
					if s, ok := p.(string); ok {
						parents = append(parents, s)
					}
				}
			}
			space := "drive"
			for _, p := range parents {
				if p == "appDataFolder" {
					space = "appDataFolder"
				}
			}
			mu.Lock()
			id := fmt.Sprintf("gd-%04d", nextID)
			nextID++
			filesByID[id] = &mockDriveFile{
				ID:      id,
				Name:    name,
				Parents: parents,
				Space:   space,
				Data:    media,
				ModTime: time.Now().UTC(),
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": name})

		case strings.HasPrefix(r.URL.Path, "/upload/drive/v3/files/") && r.Method == http.MethodPatch:
			id := strings.TrimPrefix(r.URL.Path, "/upload/drive/v3/files/")
			meta, media, err := parseMockMultipartRelated(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			f, ok := filesByID[id]
			if !ok {
				mu.Unlock()
				http.NotFound(w, r)
				return
			}
			if name, ok := meta["name"].(string); ok && name != "" {
				f.Name = name
			}
			f.Data = media
			f.ModTime = time.Now().UTC()
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": f.Name})

		case strings.HasPrefix(r.URL.Path, "/drive/v3/files/") && r.Method == http.MethodGet:
			id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
			mu.Lock()
			f, ok := filesByID[id]
			var data []byte
			if ok {
				data = append([]byte(nil), f.Data...)
			}
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			if r.URL.Query().Get("alt") == "media" {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(data)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": f.Name})

		case strings.HasPrefix(r.URL.Path, "/drive/v3/files/") && r.Method == http.MethodDelete:
			id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
			mu.Lock()
			delete(filesByID, id)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Test OAuth2 PKCE URL builder & auth code exchange helper.
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	authURL := BuildOAuthURL("test-client-id", "http://127.0.0.1:8765/cb", "state-123", challenge)
	parsedAuthURL, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsedAuthURL.Query().Get("code_challenge_method") != "S256" || parsedAuthURL.Query().Get("code_challenge") != challenge {
		t.Fatalf("invalid PKCE auth URL: %s", authURL)
	}
	exchanged, err := ExchangeAuthCode(ctx, GDriveConfig{
		ClientID:   "test-client-id",
		TokenURL:   srv.URL + "/token",
		HTTPClient: srv.Client(),
	}, "mock-auth-code", "http://127.0.0.1:8765/cb", verifier)
	if err != nil || exchanged.RefreshToken != "mock-gdrive-refresh-token" {
		t.Fatalf("ExchangeAuthCode failed: tok=%+v err=%v", exchanged, err)
	}

	gdCfg := &GDriveConfig{
		ClientID:      "test-client-id",
		ClientSecret:  "test-client-secret",
		RefreshToken:  exchanged.RefreshToken,
		TokenURL:      srv.URL + "/token",
		APIBaseURL:    srv.URL,
		UploadBaseURL: srv.URL + "/upload",
		Space:         "appDataFolder",
		HTTPClient:    srv.Client(),
	}

	dev1 := t.TempDir()
	dev2 := t.TempDir()

	// Seed realistic SillyTavern user data on Device 1.
	pngCard := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0x42}, 5120)...)
	chatJSONL := []byte("{\"user_name\":\"Neo\",\"character_name\":\"Seraphina\"}\n{\"name\":\"Seraphina\",\"mes\":\"Welcome back.\"}\n")
	worldJSON := []byte(`{"entries":{"0":{"key":["citadel"],"content":"Ancient floating citadel."}}}`)
	presetJSON := []byte(`{"temperature":0.85,"top_p":0.95,"openai_max_tokens":1024}`)

	writeTestFile(t, dev1, "characters/Seraphina.png", pngCard)
	writeTestFile(t, dev1, "chats/Seraphina/2026-12-14@18h00m00s.jsonl", chatJSONL)
	writeTestFile(t, dev1, "worlds/CitadelLore.json", worldJSON)
	writeTestFile(t, dev1, "presets/VoidDefault.json", presetJSON)

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "gdrive", GDrive: gdCfg}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "gdrive-e2ee-passphrase")
	if err != nil {
		t.Fatalf("GDrive InitVault: %v", err)
	}
	pushStats, err := m1.Push(ctx)
	if err != nil {
		t.Fatalf("GDrive Push: %v", err)
	}
	if pushStats.Uploaded != 4 {
		t.Fatalf("expected 4 uploaded files on GDrive, got %d", pushStats.Uploaded)
	}

	// Verify OAuth2 token refresh was invoked and Drive received ZERO plaintext filenames!
	mu.Lock()
	refreshes := tokenRefreshCt
	for _, f := range filesByID {
		if strings.Contains(f.Name, "Seraphina") || strings.Contains(f.Name, "Citadel") || strings.Contains(f.Name, "VoidDefault") {
			mu.Unlock()
			t.Fatalf("plaintext filename leaked to Google Drive: %q", f.Name)
		}
	}
	mu.Unlock()
	if refreshes < 1 {
		t.Fatalf("expected OAuth2 refresh_token exchange to occur")
	}

	// Pull onto a fresh second device and verify byte-identical recovery of every asset.
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "gdrive", GDrive: &GDriveConfig{
		ClientID:      gdCfg.ClientID,
		ClientSecret:  gdCfg.ClientSecret,
		RefreshToken:  gdCfg.RefreshToken,
		TokenURL:      gdCfg.TokenURL,
		APIBaseURL:    gdCfg.APIBaseURL,
		UploadBaseURL: gdCfg.UploadBaseURL,
		Space:         gdCfg.Space,
		HTTPClient:    srv.Client(),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "gdrive-e2ee-passphrase", recKey); err != nil {
		t.Fatalf("GDrive device2 Unlock: %v", err)
	}
	pullStats, err := m2.Pull(ctx)
	if err != nil {
		t.Fatalf("GDrive device2 Pull: %v", err)
	}
	if pullStats.Downloaded != 4 {
		t.Fatalf("expected 4 downloaded files, got %d", pullStats.Downloaded)
	}

	if !bytes.Equal(readTestFile(t, dev2, "characters/Seraphina.png"), pngCard) {
		t.Fatalf("character PNG mismatch")
	}
	if !bytes.Equal(readTestFile(t, dev2, "chats/Seraphina/2026-12-14@18h00m00s.jsonl"), chatJSONL) {
		t.Fatalf("chat JSONL mismatch")
	}
	if !bytes.Equal(readTestFile(t, dev2, "worlds/CitadelLore.json"), worldJSON) {
		t.Fatalf("world info JSON mismatch")
	}
	if !bytes.Equal(readTestFile(t, dev2, "presets/VoidDefault.json"), presetJSON) {
		t.Fatalf("preset JSON mismatch")
	}

	audit, err := m2.AuditSecurity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if audit["remote_filenames_blinded"] != true || audit["remote_healthy"] != true {
		t.Fatalf("GDrive AuditSecurity failed: %+v", audit)
	}
}

func parseMockMultipartRelated(r *http.Request) (map[string]any, []byte, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil, err
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	p1, err := mr.NextPart()
	if err != nil {
		return nil, nil, err
	}
	metaBytes, err := io.ReadAll(p1)
	if err != nil {
		return nil, nil, err
	}
	var meta map[string]any
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, nil, err
	}
	p2, err := mr.NextPart()
	if err != nil {
		return nil, nil, err
	}
	media, err := io.ReadAll(p2)
	if err != nil {
		return nil, nil, err
	}
	return meta, media, nil
}

func TestGCSHTTPProtocolWithServiceAccountJWT(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()

	// Generate an ephemeral RSA-2048 Service Account keypair for pure-Go RS256 JWT testing.
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA-2048 key: %v", err)
	}
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(rsaPriv)
	if err != nil {
		t.Fatalf("marshal PKCS8: %v", err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes})
	const (
		saEmail    = "voidwaifu-sync@test-project.iam.gserviceaccount.com"
		saKeyID    = "key-id-2026"
		bucketName = "voidwaifu-zk-vault-bucket"
		prefix     = "user-neo"
	)

	var (
		mu          sync.Mutex
		objects     = make(map[string][]byte)
		jwtVerified = 0
		issuedToken = "mock-gcs-jwt-bearer-token"
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" && r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.FormValue("grant_type") != jwtBearerGrantType {
				http.Error(w, "unexpected grant_type", http.StatusBadRequest)
				return
			}
			assertion := r.FormValue("assertion")
			parts := strings.Split(assertion, ".")
			if len(parts) != 3 {
				http.Error(w, "malformed JWT", http.StatusBadRequest)
				return
			}
			hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
			if err != nil {
				http.Error(w, "bad JWT header", http.StatusBadRequest)
				return
			}
			claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				http.Error(w, "bad JWT claims", http.StatusBadRequest)
				return
			}
			sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
			if err != nil {
				http.Error(w, "bad JWT sig", http.StatusBadRequest)
				return
			}

			// Cryptographically verify RS256 JWT signature against the Service Account RSA public key!
			digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(&rsaPriv.PublicKey, crypto.SHA256, digest[:], sigBytes); err != nil {
				http.Error(w, "RS256 JWT signature verification failed", http.StatusUnauthorized)
				return
			}
			var jwtHdr map[string]string
			var jwtClaims map[string]any
			_ = json.Unmarshal(hdrBytes, &jwtHdr)
			_ = json.Unmarshal(claimsBytes, &jwtClaims)
			if jwtHdr["alg"] != "RS256" || jwtHdr["kid"] != saKeyID {
				http.Error(w, "invalid JWT header fields", http.StatusBadRequest)
				return
			}
			if jwtClaims["iss"] != saEmail || jwtClaims["scope"] != GCSDefaultScope || jwtClaims["aud"] != srv.URL+"/oauth2/token" {
				http.Error(w, "invalid JWT claims", http.StatusBadRequest)
				return
			}

			mu.Lock()
			jwtVerified++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(OAuthTokenResponse{
				AccessToken: issuedToken,
				ExpiresIn:   3600,
				TokenType:   "Bearer",
			})
			return
		}

		// Require valid Bearer token on all GCS endpoints.
		if r.Header.Get("Authorization") != "Bearer "+issuedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		bucketPrefix := "/storage/v1/b/" + bucketName
		uploadPrefix := "/upload/storage/v1/b/" + bucketName + "/o"

		switch {
		case r.URL.Path == bucketPrefix && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"name": bucketName})

		case r.URL.Path == uploadPrefix && r.Method == http.MethodPost:
			objName := r.URL.Query().Get("name")
			if objName == "" {
				http.Error(w, "missing name", http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			mu.Lock()
			objects[objName] = data
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": objName,
				"size": strconv.Itoa(len(data)),
			})

		case r.URL.Path == bucketPrefix+"/o" && r.Method == http.MethodGet:
			listPrefix := r.URL.Query().Get("prefix")
			pageTok := r.URL.Query().Get("pageToken")
			mu.Lock()
			var names []string
			for k := range objects {
				if listPrefix == "" || strings.HasPrefix(k, listPrefix) {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			start := 0
			if pageTok != "" {
				start, _ = strconv.Atoi(pageTok)
			}
			end := start + 2
			if end > len(names) {
				end = len(names)
			}
			nextPage := ""
			if end < len(names) {
				nextPage = strconv.Itoa(end)
			}
			var items []map[string]any
			for _, name := range names[start:end] {
				items = append(items, map[string]any{
					"name":    name,
					"size":    strconv.Itoa(len(objects[name])),
					"updated": time.Now().UTC().Format(time.RFC3339Nano),
					"etag":    fmt.Sprintf("%x", sha256.Sum256(objects[name]))[:16],
				})
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken": nextPage,
				"items":         items,
			})

		case strings.HasPrefix(r.URL.EscapedPath(), bucketPrefix+"/o/"):
			escapedObj := strings.TrimPrefix(r.URL.EscapedPath(), bucketPrefix+"/o/")
			objName, err := url.PathUnescape(escapedObj)
			if err != nil {
				http.Error(w, "bad object path", http.StatusBadRequest)
				return
			}
			if r.Method == http.MethodGet {
				mu.Lock()
				data, ok := objects[objName]
				var cp []byte
				if ok {
					cp = append([]byte(nil), data...)
				}
				mu.Unlock()
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(cp)
				return
			}
			if r.Method == http.MethodDelete {
				mu.Lock()
				delete(objects, objName)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	saJSONBytes, _ := json.Marshal(map[string]string{
		"type":           "service_account",
		"client_email":   saEmail,
		"private_key":    string(pemKey),
		"private_key_id": saKeyID,
		"token_uri":      srv.URL + "/oauth2/token",
	})

	gcsCfg := &GCSConfig{
		Bucket:             bucketName,
		Prefix:             prefix,
		APIBaseURL:         srv.URL,
		ServiceAccountJSON: string(saJSONBytes),
		HTTPClient:         srv.Client(),
	}

	dev1 := t.TempDir()
	dev2 := t.TempDir()

	writeTestFile(t, dev1, "characters/Nova.png", bytes.Repeat([]byte("PNGDATA"), 600))
	writeTestFile(t, dev1, "chats/Nova/session.jsonl", []byte(`{"name":"Nova","mes":"Zero-knowledge GCS test"}`))

	m1 := NewManager(dev1)
	if err := m1.Configure(SyncConfig{Provider: "gcs", GCS: gcsCfg}); err != nil {
		t.Fatal(err)
	}
	recKey, _, err := m1.InitVault(ctx, "gcs-sa-jwt-passphrase")
	if err != nil {
		t.Fatalf("GCS InitVault: %v", err)
	}
	if _, err := m1.Push(ctx); err != nil {
		t.Fatalf("GCS Push: %v", err)
	}

	// Rotate epoch with purgePrior=true directly over GCS JSON API!
	rotStatus, err := m1.RotateEpoch(ctx, true)
	if err != nil {
		t.Fatalf("GCS RotateEpoch(purgePrior=true): %v", err)
	}
	if rotStatus.CurrentEpoch != 2 {
		t.Fatalf("expected epoch 2, got %d", rotStatus.CurrentEpoch)
	}

	// Pull onto a fresh second device using the same Service Account JWT authentication.
	m2 := NewManager(dev2)
	if err := m2.Configure(SyncConfig{Provider: "gcs", GCS: &GCSConfig{
		Bucket:             bucketName,
		Prefix:             prefix,
		APIBaseURL:         srv.URL,
		ServiceAccountJSON: string(saJSONBytes),
		HTTPClient:         srv.Client(),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Unlock(ctx, "gcs-sa-jwt-passphrase", recKey); err != nil {
		t.Fatalf("GCS device2 Unlock: %v", err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatalf("GCS device2 Pull: %v", err)
	}

	if !bytes.Equal(readTestFile(t, dev2, "characters/Nova.png"), bytes.Repeat([]byte("PNGDATA"), 600)) {
		t.Fatalf("GCS recovered character card mismatch")
	}
	if string(readTestFile(t, dev2, "chats/Nova/session.jsonl")) != `{"name":"Nova","mes":"Zero-knowledge GCS test"}` {
		t.Fatalf("GCS recovered chat mismatch")
	}

	mu.Lock()
	verifiedJWTCount := jwtVerified
	for objKey := range objects {
		if strings.Contains(objKey, "Nova") || strings.Contains(objKey, "session") {
			mu.Unlock()
			t.Fatalf("plaintext filename leaked to GCS bucket: %q", objKey)
		}
	}
	mu.Unlock()
	if verifiedJWTCount < 2 {
		t.Fatalf("expected both devices to authenticate via verified RS256 Service Account JWT, count=%d", verifiedJWTCount)
	}

	audit, err := m2.AuditSecurity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if audit["remote_filenames_blinded"] != true || audit["active_epoch_keys_retained"] != 1 || audit["current_epoch"] != uint64(2) {
		t.Fatalf("unexpected GCS AuditSecurity report: %+v", audit)
	}
}

func TestProduction64MiBArgon2idDerivation(t *testing.T) {
	testArgon2Override.Store(nil)
	salt, err := randomBytes(32)
	if err != nil {
		t.Fatal(err)
	}
	_, recRaw, err := GenerateRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	defer Zeroize(recRaw)

	params := activeArgon2Params()
	k1, err := DeriveRootKey("production-memory-hard-passphrase", recRaw, salt, params)
	if err != nil {
		t.Fatalf("production DeriveRootKey: %v", err)
	}
	k2, err := DeriveRootKey("production-memory-hard-passphrase", recRaw, salt, params)
	if err != nil {
		t.Fatalf("production DeriveRootKey repeat: %v", err)
	}
	if len(k1) != 32 || !bytes.Equal(k1, k2) {
		t.Fatalf("production Argon2id root key derivation not deterministic")
	}
}

func TestLockZeroizesSessionMemory(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev := t.TempDir()

	m := NewManager(dev)
	if err := m.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.InitVault(ctx, "zeroize-test-pass"); err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	rootRef := m.session.RootKey
	secDomRef := m.session.SecretsDomainKey
	signPrivRef := []byte(m.session.SignPrivKey)
	chainRef := m.session.ChainKey
	kekRef := m.session.EpochKeys[1].EpochKEK
	m.mu.Unlock()

	m.Lock()

	allZero := func(b []byte) bool {
		for _, v := range b {
			if v != 0 {
				return false
			}
		}
		return true
	}
	if !allZero(rootRef) || !allZero(secDomRef) || !allZero(signPrivRef) || !allZero(chainRef) || !allZero(kekRef) {
		t.Fatalf("Lock() failed to zeroize all in-memory key slices")
	}
	if _, err := m.Push(ctx); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("Push while locked expected ErrVaultLocked, got %v", err)
	}
}

func TestMultiDeviceAutoRefreshAfterPeerEpochRotate(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	_ = m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	recKey, _, err := m1.InitVault(ctx, "peer-rotate-pass")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dev1, "chats/ep1.jsonl", []byte(`{"ep":1}`))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Device 2 unlocks and stays unlocked at Epoch 1.
	m2 := NewManager(dev2)
	_ = m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	if _, err := m2.Unlock(ctx, "peer-rotate-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	// Device 1 performs purge rotation to Epoch 2 and pushes a new Epoch 2 file.
	if _, err := m1.RotateEpoch(ctx, true); err != nil {
		t.Fatalf("device 1 RotateEpoch(true): %v", err)
	}
	writeTestFile(t, dev1, "chats/ep2.jsonl", []byte(`{"ep":2}`))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Device 2 calls Pull without re-unlocking: must auto-refresh signed VaultHeader and decrypt Epoch 2!
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatalf("device 2 Pull after peer purge rotation: %v", err)
	}
	if m2.Status().CurrentEpoch != 2 {
		t.Fatalf("expected device 2 to advance to epoch 2, got %d", m2.Status().CurrentEpoch)
	}
	if string(readTestFile(t, dev2, "chats/ep2.jsonl")) != `{"ep":2}` {
		t.Fatalf("device 2 missing epoch 2 chat content")
	}
}

func TestDeletionPropagationAndOrphanCleanup(t *testing.T) {
	useFastTestKDF(t)
	ctx := context.Background()
	remoteDir := t.TempDir()
	dev1 := t.TempDir()
	dev2 := t.TempDir()

	m1 := NewManager(dev1)
	_ = m1.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	recKey, _, err := m1.InitVault(ctx, "delete-orphan-pass")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dev1, "chats/ephemeral.jsonl", []byte(`{"msg":"delete me"}`))
	if _, err := m1.Push(ctx); err != nil {
		t.Fatal(err)
	}

	// Idempotent push with zero changes should skip and not bump seq.
	stNoop, err := m1.Push(ctx)
	if err != nil || stNoop.Uploaded != 0 || stNoop.Skipped != 1 || stNoop.Sequence != 1 {
		t.Fatalf("expected idempotent Push skip, got %+v err=%v", stNoop, err)
	}

	m2 := NewManager(dev2)
	_ = m2.Configure(SyncConfig{Provider: "local", Local: &LocalConfig{RootDir: remoteDir}})
	if _, err := m2.Unlock(ctx, "delete-orphan-pass", recKey); err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	// Delete locally on Device 1 and push.
	if err := os.Remove(filepath.Join(dev1, "chats/ephemeral.jsonl")); err != nil {
		t.Fatal(err)
	}
	stDel, err := m1.Push(ctx)
	if err != nil || stDel.Deleted != 1 {
		t.Fatalf("expected 1 remote deletion, got %+v err=%v", stDel, err)
	}

	// Verify orphaned object blob was cleaned up on remote.
	b, _ := NewLocalBackend(LocalConfig{RootDir: remoteDir})
	objs, err := b.List(ctx, "objects/")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 0 {
		t.Fatalf("expected 0 orphaned remote blobs after file deletion, found %d", len(objs))
	}

	// Device 2 pulls and removes unmodified local copy.
	stPull, err := m2.Pull(ctx)
	if err != nil || stPull.Deleted != 1 {
		t.Fatalf("expected 1 local deletion on device 2, got %+v err=%v", stPull, err)
	}
	if _, err := os.Stat(filepath.Join(dev2, "chats/ephemeral.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("deleted file still present on device 2")
	}
}

func TestGDriveLoopbackOAuthCallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Test valid callback with matching CSRF state.
	srv, err := NewLoopbackOAuthServer("csrf-state-xyz")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	go func() {
		resp, err := http.Get(srv.RedirectURI() + "?state=csrf-state-xyz&code=auth-code-999")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	code, err := srv.Wait(ctx)
	if err != nil || code != "auth-code-999" {
		t.Fatalf("expected auth-code-999, got code=%q err=%v", code, err)
	}

	// Test CSRF state mismatch rejection.
	srvBad, err := NewLoopbackOAuthServer("expected-state")
	if err != nil {
		t.Fatal(err)
	}
	defer srvBad.Close()

	go func() {
		resp, err := http.Get(srvBad.RedirectURI() + "?state=forged-state&code=evil")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	if _, err := srvBad.Wait(ctx); err == nil {
		t.Fatalf("expected CSRF state mismatch error")
	}
}
