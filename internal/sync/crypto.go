package sync

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"path"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// ProtocolVersion is the wire format version for vault headers, manifests, and chunks.
	ProtocolVersion uint8 = 1

	// DefaultChunkSize is the maximum plaintext size per encrypted chunk (256 KiB).
	DefaultChunkSize = 256 * 1024

	// PadmeMinBucket is the minimum padded chunk size in bytes (4 KiB) to hide small file lengths.
	PadmeMinBucket = 4096

	// Production Argon2id parameters (64 MiB memory-hard, 3 iterations, 4 lanes, 32-byte key).
	ProdArgon2Time    uint32 = 3
	ProdArgon2Memory  uint32 = 64 * 1024
	ProdArgon2Threads uint8  = 4
	ProdArgon2KeyLen  uint32 = 32

	// Encryption domain identifiers.
	DomainGeneral uint8 = 0
	DomainSecrets uint8 = 1

	// HKDF domain separation info strings.
	hkdfInfoRootKey      = "voidwaifu-sync-root-v1"
	hkdfInfoEpochKEK     = "voidwaifu-epoch-kek-v1"
	hkdfInfoEpochName    = "voidwaifu-epoch-name-v1"
	hkdfInfoChainAdvance = "voidwaifu-chain-advance-v1"
	hkdfInfoEpochHeal    = "voidwaifu-epoch-heal-v1"
	hkdfInfoSecretsDom   = "voidwaifu-secrets-domain-v1"

	recoveryKeyPrefix = "vwk1-"
	chunkHeaderSize   = 4 + 1 + 1 + 8 + 4 + 16 + chacha20poly1305.NonceSizeX + (32 + chacha20poly1305.Overhead) + chacha20poly1305.NonceSizeX
)

var (
	chunkMagic = [4]byte{'V', 'W', 'C', 'H'}

	// Sentinel cryptographic and protocol errors.
	ErrInvalidPassphraseOrKey = errors.New("sync: invalid passphrase or recovery key")
	ErrInvalidRecoveryKey     = errors.New("sync: invalid recovery key format")
	ErrAuthenticationFailed   = errors.New("sync: AEAD authentication failed")
	ErrSignatureInvalid       = errors.New("sync: Ed25519 signature verification failed")
	ErrRollbackDetected       = errors.New("sync: manifest rollback attack detected")
	ErrVaultLocked            = errors.New("sync: vault is locked")
	ErrVaultNotInitialized    = errors.New("sync: vault is not initialized on remote")
	ErrEpochKeyUnavailable    = errors.New("sync: epoch key unavailable or purged")
	ErrTamperedData           = errors.New("sync: decrypted data failed integrity check")
	ErrUnsupportedVersion     = errors.New("sync: unsupported protocol version")
)

// Argon2Params records Argon2id KDF cost parameters stored in VaultHeader.
type Argon2Params struct {
	Time    uint32 `json:"time"`
	Memory  uint32 `json:"memory_kib"`
	Threads uint8  `json:"threads"`
	KeyLen  uint32 `json:"key_len"`
}

// testArgon2Override allows unit tests (same package) to select faster KDF parameters
// while production always enforces 64 MiB / 3 iterations.
var testArgon2Override atomic.Pointer[Argon2Params]

func activeArgon2Params() Argon2Params {
	if p := testArgon2Override.Load(); p != nil {
		return *p
	}
	return Argon2Params{
		Time:    ProdArgon2Time,
		Memory:  ProdArgon2Memory,
		Threads: ProdArgon2Threads,
		KeyLen:  ProdArgon2KeyLen,
	}
}

func validateArgon2Params(p Argon2Params) error {
	if p.KeyLen != 32 {
		return fmt.Errorf("sync: invalid argon2 key_len %d (must be 32)", p.KeyLen)
	}
	if p.Threads < 1 {
		return fmt.Errorf("sync: invalid argon2 threads %d", p.Threads)
	}
	if testArgon2Override.Load() != nil {
		if p.Time < 1 || p.Memory < 64 {
			return fmt.Errorf("sync: invalid test argon2 params: time=%d memory=%d", p.Time, p.Memory)
		}
		return nil
	}
	if p.Time < ProdArgon2Time || p.Memory < ProdArgon2Memory {
		return fmt.Errorf("sync: weak argon2 params rejected (time=%d, memory=%d KiB)", p.Time, p.Memory)
	}
	return nil
}

// Zeroize overwrites sensitive byte slices in place with zeros.
func Zeroize(b []byte) {
	if len(b) == 0 {
		return
	}
	clear(b)
	runtime.KeepAlive(b)
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("sync: CSPRNG read failed: %w", err)
	}
	return b, nil
}

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateRecoveryKey creates a 256-bit random Recovery Secret Key formatted as
// "vwk1-xxxx-xxxx-..." (RFC 4648 base32 without padding, lowercase, grouped in 4s).
func GenerateRecoveryKey() (string, []byte, error) {
	raw, err := randomBytes(32)
	if err != nil {
		return "", nil, err
	}
	encoded := strings.ToLower(base32NoPad.EncodeToString(raw))
	var sb strings.Builder
	sb.WriteString(recoveryKeyPrefix)
	for i := 0; i < len(encoded); i += 4 {
		if i > 0 {
			sb.WriteByte('-')
		}
		end := i + 4
		if end > len(encoded) {
			end = len(encoded)
		}
		sb.WriteString(encoded[i:end])
	}
	return sb.String(), raw, nil
}

// ParseRecoveryKey validates and decodes a "vwk1-..." formatted Recovery Secret Key.
func ParseRecoveryKey(formatted string) ([]byte, error) {
	s := strings.TrimSpace(strings.ToLower(formatted))
	if !strings.HasPrefix(s, recoveryKeyPrefix) {
		return nil, ErrInvalidRecoveryKey
	}
	body := strings.TrimPrefix(s, recoveryKeyPrefix)
	body = strings.ReplaceAll(body, "-", "")
	body = strings.ReplaceAll(body, " ", "")
	if body == "" {
		return nil, ErrInvalidRecoveryKey
	}
	raw, err := base32NoPad.DecodeString(strings.ToUpper(body))
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidRecoveryKey
	}
	return raw, nil
}

// DeriveRootKey performs dual-factor root key derivation combining an Argon2id-stretched
// user passphrase and the 256-bit Recovery Secret Key via HKDF-SHA256.
func DeriveRootKey(passphrase string, recoveryKey []byte, salt []byte, params Argon2Params) ([]byte, error) {
	if passphrase == "" {
		return nil, errors.New("sync: passphrase must not be empty")
	}
	if len(recoveryKey) != 32 {
		return nil, ErrInvalidRecoveryKey
	}
	if len(salt) != 32 {
		return nil, errors.New("sync: salt must be 32 bytes")
	}
	if err := validateArgon2Params(params); err != nil {
		return nil, err
	}

	argonKey := argon2.IDKey([]byte(passphrase), salt, params.Time, params.Memory, params.Threads, params.KeyLen)
	defer Zeroize(argonKey)

	ikm := make([]byte, len(argonKey)+len(recoveryKey))
	copy(ikm, argonKey)
	copy(ikm[len(argonKey):], recoveryKey)
	defer Zeroize(ikm)

	rootKey, err := hkdf.Key(sha256.New, ikm, salt, hkdfInfoRootKey, 32)
	if err != nil {
		return nil, fmt.Errorf("sync: derive root key: %w", err)
	}
	return rootKey, nil
}

// DeriveSecretsDomainKey derives an independent root domain key for secrets.json encryption.
func DeriveSecretsDomainKey(rootKey, vaultSalt []byte) ([]byte, error) {
	if len(rootKey) != 32 || len(vaultSalt) != 32 {
		return nil, errors.New("sync: invalid key or salt length for secrets domain")
	}
	return hkdf.Key(sha256.New, rootKey, vaultSalt, hkdfInfoSecretsDom, 32)
}

// EpochKeyMaterial stores the derived keys for a single cryptographic epoch.
type EpochKeyMaterial struct {
	EpochID         uint64    `json:"epoch_id"`
	EpochSalt       []byte    `json:"epoch_salt"`
	EpochKEK        []byte    `json:"epoch_kek"`
	EpochNameKey    []byte    `json:"epoch_name_key"`
	SecretsEpochKEK []byte    `json:"secrets_epoch_kek"`
	CreatedAt       time.Time `json:"created_at"`
}

// Zeroize wipes all key material inside this epoch record.
func (e *EpochKeyMaterial) Zeroize() {
	if e == nil {
		return
	}
	Zeroize(e.EpochSalt)
	Zeroize(e.EpochKEK)
	Zeroize(e.EpochNameKey)
	Zeroize(e.SecretsEpochKEK)
	e.EpochSalt = nil
	e.EpochKEK = nil
	e.EpochNameKey = nil
	e.SecretsEpochKEK = nil
}

// PQHealRecord captures the public encapsulation artifacts of a Hybrid PQ epoch heal.
// It contains zero secret material and is stored in VaultHeader for auditability.
type PQHealRecord struct {
	EpochID            uint64    `json:"epoch_id"`
	HealSalt           []byte    `json:"heal_salt"`
	EphemeralX25519Pub []byte    `json:"ephemeral_x25519_pub"`
	MLKEM768Ciphertext []byte    `json:"mlkem768_ciphertext"`
	RotatedAt          time.Time `json:"rotated_at"`
}

// AdvanceOneWayRatchet advances a one-way HKDF-SHA256 hash ratchet by one epoch.
// The input chainKey slice is overwritten in place with NextChainKey and the old
// chain key is immediately zeroized so prior epochs cannot be derived from future state.
func AdvanceOneWayRatchet(epochID uint64, chainKey []byte, secretsDomainKey []byte) (*EpochKeyMaterial, error) {
	if len(chainKey) != 32 {
		return nil, errors.New("sync: chain key must be 32 bytes")
	}
	if len(secretsDomainKey) != 32 {
		return nil, errors.New("sync: secrets domain key must be 32 bytes")
	}
	epochSalt, err := randomBytes(32)
	if err != nil {
		return nil, err
	}

	epochKEK, err := hkdf.Key(sha256.New, chainKey, epochSalt, hkdfInfoEpochKEK, 32)
	if err != nil {
		return nil, fmt.Errorf("sync: derive epoch KEK: %w", err)
	}
	epochNameKey, err := hkdf.Key(sha256.New, epochKEK, epochSalt, hkdfInfoEpochName, 32)
	if err != nil {
		Zeroize(epochKEK)
		return nil, fmt.Errorf("sync: derive epoch name key: %w", err)
	}

	// Derive secrets.json epoch KEK from an independent HKDF branch combining ChainKey
	// and SecretsDomainKey so compromising EpochKEK alone cannot decrypt secrets.json.
	secIKM := make([]byte, len(chainKey)+len(secretsDomainKey))
	copy(secIKM, chainKey)
	copy(secIKM[len(chainKey):], secretsDomainKey)
	secretsEpochKEK, err := hkdf.Key(sha256.New, secIKM, epochSalt, hkdfInfoSecretsDom, 32)
	Zeroize(secIKM)
	if err != nil {
		Zeroize(epochKEK)
		Zeroize(epochNameKey)
		return nil, fmt.Errorf("sync: derive secrets epoch KEK: %w", err)
	}

	nextChainKey, err := hkdf.Key(sha256.New, chainKey, epochSalt, hkdfInfoChainAdvance, 32)
	if err != nil {
		Zeroize(epochKEK)
		Zeroize(epochNameKey)
		Zeroize(secretsEpochKEK)
		return nil, fmt.Errorf("sync: advance chain key: %w", err)
	}

	// Immediately zeroize the previous chain key and overwrite in place.
	Zeroize(chainKey)
	copy(chainKey, nextChainKey)
	Zeroize(nextChainKey)

	return &EpochKeyMaterial{
		EpochID:         epochID,
		EpochSalt:       epochSalt,
		EpochKEK:        epochKEK,
		EpochNameKey:    epochNameKey,
		SecretsEpochKEK: secretsEpochKEK,
		CreatedAt:       time.Now().UTC(),
	}, nil
}

// HealEpochHybridPQ performs Post-Compromise Security healing by mixing fresh CSPRNG
// entropy, an ephemeral X25519 ECDH shared secret, and a NIST FIPS 203 ML-KEM-768
// shared secret into the chain key, then advancing the one-way hash ratchet.
// The provided chainKey is immediately zeroized and replaced with the post-advance key.
func HealEpochHybridPQ(
	newEpochID uint64,
	chainKey []byte,
	secretsDomainKey []byte,
	vaultX25519Priv *ecdh.PrivateKey,
	vaultMLKEMPriv *mlkem.DecapsulationKey768,
) (*EpochKeyMaterial, *PQHealRecord, error) {
	if len(chainKey) != 32 {
		return nil, nil, errors.New("sync: chain key must be 32 bytes")
	}
	if len(secretsDomainKey) != 32 {
		return nil, nil, errors.New("sync: secrets domain key must be 32 bytes")
	}
	if vaultX25519Priv == nil || vaultMLKEMPriv == nil {
		return nil, nil, errors.New("sync: hybrid PQ vault keys required for epoch heal")
	}

	freshEntropy, err := randomBytes(32)
	if err != nil {
		return nil, nil, err
	}
	defer Zeroize(freshEntropy)

	healSalt, err := randomBytes(32)
	if err != nil {
		return nil, nil, err
	}

	// Ephemeral X25519 ECDH against the vault's X25519 public key.
	ephX25519, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: generate ephemeral X25519 key: %w", err)
	}
	x25519SS, err := ephX25519.ECDH(vaultX25519Priv.PublicKey())
	if err != nil {
		return nil, nil, fmt.Errorf("sync: X25519 ECDH encapsulate: %w", err)
	}
	defer Zeroize(x25519SS)

	// Verify decapsulation consistency on the vault private key side.
	x25519Decap, err := vaultX25519Priv.ECDH(ephX25519.PublicKey())
	if err != nil {
		return nil, nil, fmt.Errorf("sync: X25519 ECDH decapsulate: %w", err)
	}
	if subtle.ConstantTimeCompare(x25519SS, x25519Decap) != 1 {
		Zeroize(x25519Decap)
		return nil, nil, errors.New("sync: X25519 self-check mismatch")
	}
	Zeroize(x25519Decap)

	// NIST FIPS 203 ML-KEM-768 encapsulation against the vault's public encapsulation key.
	mlkemSS, mlkemCT := vaultMLKEMPriv.EncapsulationKey().Encapsulate()
	defer Zeroize(mlkemSS)

	mlkemDecap, err := vaultMLKEMPriv.Decapsulate(mlkemCT)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: ML-KEM-768 decapsulate check: %w", err)
	}
	if subtle.ConstantTimeCompare(mlkemSS, mlkemDecap) != 1 {
		Zeroize(mlkemDecap)
		return nil, nil, errors.New("sync: ML-KEM-768 self-check mismatch")
	}
	Zeroize(mlkemDecap)

	// Combine OldChainKey || FreshEntropy || X25519SS || MLKEMSS -> HealedPreKey.
	ikm := make([]byte, 0, len(chainKey)+len(freshEntropy)+len(x25519SS)+len(mlkemSS))
	ikm = append(ikm, chainKey...)
	ikm = append(ikm, freshEntropy...)
	ikm = append(ikm, x25519SS...)
	ikm = append(ikm, mlkemSS...)
	defer Zeroize(ikm)

	healedChainKey, err := hkdf.Key(sha256.New, ikm, healSalt, hkdfInfoEpochHeal, 32)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: heal chain key: %w", err)
	}

	// Zeroize old chainKey and move healedChainKey into chainKey before advancing ratchet.
	Zeroize(chainKey)
	copy(chainKey, healedChainKey)
	Zeroize(healedChainKey)

	epochMat, err := AdvanceOneWayRatchet(newEpochID, chainKey, secretsDomainKey)
	if err != nil {
		return nil, nil, err
	}

	record := &PQHealRecord{
		EpochID:            newEpochID,
		HealSalt:           healSalt,
		EphemeralX25519Pub: ephX25519.PublicKey().Bytes(),
		MLKEM768Ciphertext: mlkemCT,
		RotatedAt:          time.Now().UTC(),
	}
	return epochMat, record, nil
}

// PadmePaddedLength computes the Padmé padded bucket length (minimum PadmeMinBucket)
// for a plaintext payload of plainLen bytes plus its 4-byte length prefix.
func PadmePaddedLength(plainLen int) int {
	unpadded := plainLen + 4
	if unpadded <= PadmeMinBucket {
		return PadmeMinBucket
	}
	u := uint64(unpadded)
	e := bits.Len64(u) - 1
	s := bits.Len64(uint64(e))
	lastBits := e - s
	mask := (uint64(1) << lastBits) - 1
	return int((u + mask) &^ mask)
}

// PadmePad prepends a 4-byte big-endian length prefix and zero-pads to the Padmé bucket size.
func PadmePad(plaintext []byte) ([]byte, error) {
	if len(plaintext) > 16*1024*1024 {
		return nil, fmt.Errorf("sync: plaintext chunk exceeds max allowed size (%d bytes)", len(plaintext))
	}
	targetLen := PadmePaddedLength(len(plaintext))
	out := make([]byte, targetLen)
	binary.BigEndian.PutUint32(out[:4], uint32(len(plaintext)))
	copy(out[4:], plaintext)
	return out, nil
}

// PadmeUnpad validates the Padmé bucket length and padding bytes and extracts the original plaintext.
func PadmeUnpad(padded []byte) ([]byte, error) {
	if len(padded) < PadmeMinBucket {
		return nil, ErrTamperedData
	}
	plainLen := int(binary.BigEndian.Uint32(padded[:4]))
	if plainLen < 0 || plainLen > len(padded)-4 {
		return nil, ErrTamperedData
	}
	if len(padded) != PadmePaddedLength(plainLen) {
		return nil, ErrTamperedData
	}
	var padCheck byte
	for i := 4 + plainLen; i < len(padded); i++ {
		padCheck |= padded[i]
	}
	if padCheck != 0 {
		return nil, ErrTamperedData
	}
	out := make([]byte, plainLen)
	copy(out, padded[4:4+plainLen])
	return out, nil
}

// LogicalPathHash computes the domain-separated SHA-256 hash of a normalized relative path.
func LogicalPathHash(relPath string) [32]byte {
	norm := path.Clean(strings.ReplaceAll(relPath, "\\", "/"))
	return sha256.Sum256([]byte(norm))
}

// BlindedObjectPath computes the remote object key using HMAC-SHA256 under EpochNameKey.
// Remote storage sees only "objects/<64-hex>.vwenc" with zero plaintext filename leakage.
func BlindedObjectPath(epochNameKey []byte, blobID string) string {
	mac := hmac.New(sha256.New, epochNameKey)
	mac.Write([]byte("voidwaifu-blob-name-v1:"))
	mac.Write([]byte(blobID))
	return fmt.Sprintf("objects/%x.vwenc", mac.Sum(nil))
}

func buildDEKAAD(version uint8, domain uint8, epochID uint64, blobID []byte) []byte {
	aad := make([]byte, 0, 1+3+1+8+len(blobID))
	aad = append(aad, version)
	aad = append(aad, 'd', 'e', 'k')
	aad = append(aad, domain)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], epochID)
	aad = append(aad, b8[:]...)
	aad = append(aad, blobID...)
	return aad
}

func buildChunkAAD(version uint8, domain uint8, epochID uint64, blobID []byte, chunkIndex uint32, pathHash [32]byte) []byte {
	aad := make([]byte, 0, 1+5+1+8+len(blobID)+4+32)
	aad = append(aad, version)
	aad = append(aad, 'c', 'h', 'u', 'n', 'k')
	aad = append(aad, domain)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], epochID)
	aad = append(aad, b8[:]...)
	aad = append(aad, blobID...)
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], chunkIndex)
	aad = append(aad, b4[:]...)
	aad = append(aad, pathHash[:]...)
	return aad
}

// EncryptChunk encrypts a single file chunk with a fresh random 32-byte ChunkDEK,
// wraps the ChunkDEK under kek (EpochKEK or SecretsEpochKEK), applies Padmé padding,
// and authenticates with strict XChaCha20-Poly1305 AAD binding epoch, blob, index, and path.
func EncryptChunk(
	kek []byte,
	domain uint8,
	epochID uint64,
	blobID []byte,
	chunkIndex uint32,
	relPath string,
	plaintext []byte,
) ([]byte, error) {
	if len(kek) != chacha20poly1305.KeySize {
		return nil, errors.New("sync: invalid KEK length")
	}
	if len(blobID) != 16 {
		return nil, errors.New("sync: blobID must be 16 bytes")
	}

	padded, err := PadmePad(plaintext)
	if err != nil {
		return nil, err
	}
	defer Zeroize(padded)

	chunkDEK, err := randomBytes(chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	defer Zeroize(chunkDEK)

	wrapNonce, err := randomBytes(chacha20poly1305.NonceSizeX)
	if err != nil {
		return nil, err
	}
	chunkNonce, err := randomBytes(chacha20poly1305.NonceSizeX)
	if err != nil {
		return nil, err
	}

	kekAEAD, err := chacha20poly1305.NewX(kek)
	if err != nil {
		return nil, err
	}
	dekAAD := buildDEKAAD(ProtocolVersion, domain, epochID, blobID)
	wrappedDEK := kekAEAD.Seal(nil, wrapNonce, chunkDEK, dekAAD)

	chunkAEAD, err := chacha20poly1305.NewX(chunkDEK)
	if err != nil {
		return nil, err
	}
	pathHash := LogicalPathHash(relPath)
	chunkAAD := buildChunkAAD(ProtocolVersion, domain, epochID, blobID, chunkIndex, pathHash)
	ciphertext := chunkAEAD.Seal(nil, chunkNonce, padded, chunkAAD)

	out := make([]byte, chunkHeaderSize+len(ciphertext))
	copy(out[0:4], chunkMagic[:])
	out[4] = ProtocolVersion
	out[5] = domain
	binary.BigEndian.PutUint64(out[6:14], epochID)
	binary.BigEndian.PutUint32(out[14:18], chunkIndex)
	copy(out[18:34], blobID)
	copy(out[34:58], wrapNonce)
	copy(out[58:106], wrappedDEK)
	copy(out[106:130], chunkNonce)
	copy(out[130:], ciphertext)
	return out, nil
}

// DecryptChunk validates the chunk envelope, unwraps its per-chunk DEK under kek,
// verifies XChaCha20-Poly1305 AAD, and removes Padmé padding.
func DecryptChunk(
	kek []byte,
	expectedDomain uint8,
	expectedEpochID uint64,
	expectedBlobID []byte,
	expectedChunkIndex uint32,
	relPath string,
	blob []byte,
) ([]byte, error) {
	if len(kek) != chacha20poly1305.KeySize {
		return nil, errors.New("sync: invalid KEK length")
	}
	if len(expectedBlobID) != 16 {
		return nil, errors.New("sync: expectedBlobID must be 16 bytes")
	}
	if len(blob) < chunkHeaderSize+PadmeMinBucket+chacha20poly1305.Overhead {
		return nil, ErrAuthenticationFailed
	}
	if !bytes.Equal(blob[0:4], chunkMagic[:]) {
		return nil, ErrAuthenticationFailed
	}
	version := blob[4]
	if version != ProtocolVersion {
		return nil, ErrUnsupportedVersion
	}
	domain := blob[5]
	epochID := binary.BigEndian.Uint64(blob[6:14])
	chunkIndex := binary.BigEndian.Uint32(blob[14:18])
	blobID := blob[18:34]
	wrapNonce := blob[34:58]
	wrappedDEK := blob[58:106]
	chunkNonce := blob[106:130]
	ciphertext := blob[130:]

	if domain != expectedDomain || epochID != expectedEpochID || chunkIndex != expectedChunkIndex || subtle.ConstantTimeCompare(blobID, expectedBlobID) != 1 {
		return nil, ErrAuthenticationFailed
	}

	kekAEAD, err := chacha20poly1305.NewX(kek)
	if err != nil {
		return nil, err
	}
	dekAAD := buildDEKAAD(version, domain, epochID, blobID)
	chunkDEK, err := kekAEAD.Open(nil, wrapNonce, wrappedDEK, dekAAD)
	if err != nil {
		return nil, ErrAuthenticationFailed
	}
	defer Zeroize(chunkDEK)

	chunkAEAD, err := chacha20poly1305.NewX(chunkDEK)
	if err != nil {
		return nil, err
	}
	pathHash := LogicalPathHash(relPath)
	chunkAAD := buildChunkAAD(version, domain, epochID, blobID, chunkIndex, pathHash)
	padded, err := chunkAEAD.Open(nil, chunkNonce, ciphertext, chunkAAD)
	if err != nil {
		return nil, ErrAuthenticationFailed
	}
	defer Zeroize(padded)

	return PadmeUnpad(padded)
}

// KeyringEnvelope holds the sensitive vault key material encrypted inside VaultHeader under RootKey.
type KeyringEnvelope struct {
	Version       uint8                        `json:"version"`
	VaultID       string                       `json:"vault_id"`
	SignPrivKey   []byte                       `json:"sign_priv_key"`
	X25519PrivKey []byte                       `json:"x25519_priv_key"`
	MLKEM768Seed  []byte                       `json:"mlkem768_seed"`
	CurrentEpoch  uint64                       `json:"current_epoch"`
	ChainKey      []byte                       `json:"chain_key"`
	EpochKeys     map[uint64]*EpochKeyMaterial `json:"epoch_keys"`
}

// Zeroize wipes all secret byte slices inside the KeyringEnvelope.
func (k *KeyringEnvelope) Zeroize() {
	if k == nil {
		return
	}
	Zeroize(k.SignPrivKey)
	Zeroize(k.X25519PrivKey)
	Zeroize(k.MLKEM768Seed)
	Zeroize(k.ChainKey)
	for id, mat := range k.EpochKeys {
		mat.Zeroize()
		delete(k.EpochKeys, id)
	}
	k.SignPrivKey = nil
	k.X25519PrivKey = nil
	k.MLKEM768Seed = nil
	k.ChainKey = nil
}

// VaultHeader is stored on remote storage as "vault.vwheader".
// All public parameters are authenticated by both AAD (under RootKey) and Ed25519 signature.
type VaultHeader struct {
	Version           uint8         `json:"version"`
	VaultID           string        `json:"vault_id"`
	Salt              []byte        `json:"salt"`
	Argon2            Argon2Params  `json:"argon2"`
	SignPubKey        []byte        `json:"sign_pub_key"`
	X25519PubKey      []byte        `json:"x25519_pub_key"`
	MLKEM768PubKey    []byte        `json:"mlkem768_pub_key"`
	CurrentEpoch      uint64        `json:"current_epoch"`
	LastHealRecord    *PQHealRecord `json:"last_heal_record,omitempty"`
	KeyringNonce      []byte        `json:"keyring_nonce"`
	KeyringCiphertext []byte        `json:"keyring_ciphertext"`
	UpdatedAt         time.Time     `json:"updated_at"`
	Signature         []byte        `json:"signature"`
}

func appendLenPrefixed(dst []byte, b []byte) []byte {
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], uint32(len(b)))
	dst = append(dst, b4[:]...)
	return append(dst, b...)
}

func buildVaultHeaderAAD(hdr *VaultHeader) []byte {
	var b []byte
	b = append(b, hdr.Version)
	b = append(b, []byte("vault-header-aead")...)
	b = appendLenPrefixed(b, []byte(hdr.VaultID))
	b = appendLenPrefixed(b, hdr.Salt)
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], hdr.Argon2.Time)
	b = append(b, b4[:]...)
	binary.BigEndian.PutUint32(b4[:], hdr.Argon2.Memory)
	b = append(b, b4[:]...)
	b = append(b, hdr.Argon2.Threads)
	binary.BigEndian.PutUint32(b4[:], hdr.Argon2.KeyLen)
	b = append(b, b4[:]...)
	b = appendLenPrefixed(b, hdr.SignPubKey)
	b = appendLenPrefixed(b, hdr.X25519PubKey)
	b = appendLenPrefixed(b, hdr.MLKEM768PubKey)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], hdr.CurrentEpoch)
	b = append(b, b8[:]...)
	return b
}

func buildVaultHeaderSignMessage(hdr *VaultHeader) []byte {
	b := buildVaultHeaderAAD(hdr)
	b = append(b, []byte("vault-header-sig")...)
	b = appendLenPrefixed(b, hdr.KeyringNonce)
	ctHash := sha256.Sum256(hdr.KeyringCiphertext)
	b = append(b, ctHash[:]...)
	return b
}

// SealVaultHeader encrypts env under rootKey into hdr and signs hdr with signPriv.
func SealVaultHeader(rootKey []byte, hdr *VaultHeader, env *KeyringEnvelope, signPriv ed25519.PrivateKey) error {
	if len(rootKey) != chacha20poly1305.KeySize {
		return errors.New("sync: invalid root key length")
	}
	if len(signPriv) != ed25519.PrivateKeySize {
		return errors.New("sync: invalid Ed25519 private key")
	}
	plain, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("sync: marshal keyring envelope: %w", err)
	}
	defer Zeroize(plain)

	nonce, err := randomBytes(chacha20poly1305.NonceSizeX)
	if err != nil {
		return err
	}
	aead, err := chacha20poly1305.NewX(rootKey)
	if err != nil {
		return err
	}
	aad := buildVaultHeaderAAD(hdr)
	hdr.KeyringNonce = nonce
	hdr.KeyringCiphertext = aead.Seal(nil, nonce, plain, aad)
	hdr.UpdatedAt = time.Now().UTC()
	msg := buildVaultHeaderSignMessage(hdr)
	hdr.Signature = ed25519.Sign(signPriv, msg)
	return nil
}

// VerifyVaultHeader checks VaultHeader version, Argon2 parameters, optional pinned
// signing public key, and Ed25519 signature.
func VerifyVaultHeader(hdr *VaultHeader, pinnedSignPub []byte) error {
	if hdr == nil {
		return ErrVaultNotInitialized
	}
	if hdr.Version != ProtocolVersion {
		return ErrUnsupportedVersion
	}
	if err := validateArgon2Params(hdr.Argon2); err != nil {
		return err
	}
	if len(hdr.SignPubKey) != ed25519.PublicKeySize || len(hdr.Signature) != ed25519.SignatureSize {
		return ErrSignatureInvalid
	}
	if len(pinnedSignPub) > 0 {
		if len(pinnedSignPub) != ed25519.PublicKeySize || subtle.ConstantTimeCompare(hdr.SignPubKey, pinnedSignPub) != 1 {
			return ErrSignatureInvalid
		}
	}
	msg := buildVaultHeaderSignMessage(hdr)
	if !ed25519.Verify(ed25519.PublicKey(hdr.SignPubKey), msg, hdr.Signature) {
		return ErrSignatureInvalid
	}
	return nil
}

// OpenVaultHeader decrypts and validates the KeyringEnvelope from hdr using rootKey.
func OpenVaultHeader(rootKey []byte, hdr *VaultHeader) (*KeyringEnvelope, error) {
	if len(rootKey) != chacha20poly1305.KeySize {
		return nil, ErrInvalidPassphraseOrKey
	}
	if len(hdr.KeyringNonce) != chacha20poly1305.NonceSizeX {
		return nil, ErrAuthenticationFailed
	}
	aead, err := chacha20poly1305.NewX(rootKey)
	if err != nil {
		return nil, err
	}
	aad := buildVaultHeaderAAD(hdr)
	plain, err := aead.Open(nil, hdr.KeyringNonce, hdr.KeyringCiphertext, aad)
	if err != nil {
		return nil, ErrInvalidPassphraseOrKey
	}
	defer Zeroize(plain)

	var env KeyringEnvelope
	if err := json.Unmarshal(plain, &env); err != nil {
		return nil, fmt.Errorf("sync: unmarshal keyring envelope: %w", err)
	}
	if env.Version != ProtocolVersion || env.VaultID != hdr.VaultID || env.CurrentEpoch != hdr.CurrentEpoch {
		env.Zeroize()
		return nil, ErrTamperedData
	}
	if len(env.SignPrivKey) != ed25519.PrivateKeySize {
		env.Zeroize()
		return nil, ErrTamperedData
	}
	derivedPub := ed25519.PrivateKey(env.SignPrivKey).Public().(ed25519.PublicKey)
	if subtle.ConstantTimeCompare(derivedPub, hdr.SignPubKey) != 1 {
		env.Zeroize()
		return nil, ErrSignatureInvalid
	}
	return &env, nil
}

// KeyFingerprint returns the canonical SHA-256 fingerprint of a public signing key.
func KeyFingerprint(pubKey []byte) string {
	if len(pubKey) == 0 {
		return ""
	}
	sum := sha256.Sum256(pubKey)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ManifestChunk describes a single encrypted Padmé-padded chunk of a synced file.
type ManifestChunk struct {
	Index      uint32 `json:"index"`
	BlobID     string `json:"blob_id"`
	RemoteKey  string `json:"remote_key"`
	PlainSize  int    `json:"plain_size"`
	CipherSize int    `json:"cipher_size"`
}

// ManifestFile describes a synced logical file inside the encrypted manifest.
type ManifestFile struct {
	RelPath string          `json:"rel_path"`
	Size    int64           `json:"size"`
	SHA256  string          `json:"sha256"`
	ModTime time.Time       `json:"mod_time"`
	Mode    uint32          `json:"mode"`
	Domain  uint8           `json:"domain"`
	EpochID uint64          `json:"epoch_id"`
	Chunks  []ManifestChunk `json:"chunks"`
}

// ManifestPayload is the plaintext structure encrypted inside SignedManifest.
type ManifestPayload struct {
	Version   uint8                   `json:"version"`
	VaultID   string                  `json:"vault_id"`
	EpochID   uint64                  `json:"epoch_id"`
	Seq       uint64                  `json:"seq"`
	UpdatedAt time.Time               `json:"updated_at"`
	Files     map[string]ManifestFile `json:"files"`
	Deleted   map[string]time.Time    `json:"deleted,omitempty"`
}

// SignedManifest is stored on remote storage as "manifest.vwman".
type SignedManifest struct {
	Version        uint8     `json:"version"`
	VaultID        string    `json:"vault_id"`
	EpochID        uint64    `json:"epoch_id"`
	Seq            uint64    `json:"seq"`
	Nonce          []byte    `json:"nonce"`
	Ciphertext     []byte    `json:"ciphertext"`
	CiphertextHash []byte    `json:"ciphertext_hash"`
	Signature      []byte    `json:"signature"`
	CreatedAt      time.Time `json:"created_at"`
}

func buildManifestAAD(version uint8, vaultID string, epochID, seq uint64) []byte {
	var b []byte
	b = append(b, version)
	b = append(b, []byte("manifest-aead")...)
	b = appendLenPrefixed(b, []byte(vaultID))
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], epochID)
	b = append(b, b8[:]...)
	binary.BigEndian.PutUint64(b8[:], seq)
	b = append(b, b8[:]...)
	return b
}

func buildManifestSignMessage(version uint8, vaultID string, epochID, seq uint64, ciphertextHash []byte) []byte {
	var b []byte
	b = append(b, version)
	b = append(b, []byte("manifest")...)
	b = appendLenPrefixed(b, []byte(vaultID))
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], epochID)
	b = append(b, b8[:]...)
	binary.BigEndian.PutUint64(b8[:], seq)
	b = append(b, b8[:]...)
	b = append(b, ciphertextHash...)
	return b
}

// SealManifest encrypts payload under epochKEK and signs the envelope with Ed25519.
func SealManifest(payload *ManifestPayload, epochKEK []byte, signPriv ed25519.PrivateKey) (*SignedManifest, error) {
	if payload == nil {
		return nil, errors.New("sync: nil manifest payload")
	}
	if len(epochKEK) != chacha20poly1305.KeySize {
		return nil, errors.New("sync: invalid epoch KEK length")
	}
	if len(signPriv) != ed25519.PrivateKeySize {
		return nil, errors.New("sync: invalid Ed25519 private key")
	}
	payload.Version = ProtocolVersion
	if payload.UpdatedAt.IsZero() {
		payload.UpdatedAt = time.Now().UTC()
	}
	if payload.Files == nil {
		payload.Files = make(map[string]ManifestFile)
	}

	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("sync: marshal manifest payload: %w", err)
	}
	defer Zeroize(plain)

	nonce, err := randomBytes(chacha20poly1305.NonceSizeX)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(epochKEK)
	if err != nil {
		return nil, err
	}
	aad := buildManifestAAD(ProtocolVersion, payload.VaultID, payload.EpochID, payload.Seq)
	ct := aead.Seal(nil, nonce, plain, aad)
	ctHash := sha256.Sum256(ct)

	sigMsg := buildManifestSignMessage(ProtocolVersion, payload.VaultID, payload.EpochID, payload.Seq, ctHash[:])
	sig := ed25519.Sign(signPriv, sigMsg)

	return &SignedManifest{
		Version:        ProtocolVersion,
		VaultID:        payload.VaultID,
		EpochID:        payload.EpochID,
		Seq:            payload.Seq,
		Nonce:          nonce,
		Ciphertext:     ct,
		CiphertextHash: ctHash[:],
		Signature:      sig,
		CreatedAt:      time.Now().UTC(),
	}, nil
}

// VerifyManifestEnvelope checks manifest version, vault ID, ciphertext hash, Ed25519 signature,
// and anti-rollback sequence monotonicity before decryption.
func VerifyManifestEnvelope(m *SignedManifest, expectedVaultID string, pinnedSignPub ed25519.PublicKey, lastSeenSeq uint64) error {
	if m == nil {
		return ErrNotFound
	}
	if m.Version != ProtocolVersion {
		return ErrUnsupportedVersion
	}
	if expectedVaultID != "" && m.VaultID != expectedVaultID {
		return ErrSignatureInvalid
	}
	if len(pinnedSignPub) != ed25519.PublicKeySize || len(m.Signature) != ed25519.SignatureSize {
		return ErrSignatureInvalid
	}
	actualHash := sha256.Sum256(m.Ciphertext)
	if subtle.ConstantTimeCompare(m.CiphertextHash, actualHash[:]) != 1 {
		return ErrSignatureInvalid
	}
	sigMsg := buildManifestSignMessage(m.Version, m.VaultID, m.EpochID, m.Seq, actualHash[:])
	if !ed25519.Verify(pinnedSignPub, sigMsg, m.Signature) {
		return ErrSignatureInvalid
	}
	if m.Seq < lastSeenSeq {
		return fmt.Errorf("%w: remote seq %d < local pinned seq %d", ErrRollbackDetected, m.Seq, lastSeenSeq)
	}
	return nil
}

// OpenManifest decrypts a previously verified SignedManifest using the epoch's KEK.
func OpenManifest(m *SignedManifest, epochKEK []byte) (*ManifestPayload, error) {
	if len(epochKEK) != chacha20poly1305.KeySize {
		return nil, ErrEpochKeyUnavailable
	}
	if len(m.Nonce) != chacha20poly1305.NonceSizeX {
		return nil, ErrAuthenticationFailed
	}
	aead, err := chacha20poly1305.NewX(epochKEK)
	if err != nil {
		return nil, err
	}
	aad := buildManifestAAD(m.Version, m.VaultID, m.EpochID, m.Seq)
	plain, err := aead.Open(nil, m.Nonce, m.Ciphertext, aad)
	if err != nil {
		return nil, ErrAuthenticationFailed
	}
	defer Zeroize(plain)

	var payload ManifestPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, fmt.Errorf("sync: unmarshal manifest payload: %w", err)
	}
	if payload.Version != ProtocolVersion || payload.VaultID != m.VaultID || payload.EpochID != m.EpochID || payload.Seq != m.Seq {
		return nil, ErrTamperedData
	}
	if payload.Files == nil {
		payload.Files = make(map[string]ManifestFile)
	}
	return &payload, nil
}
