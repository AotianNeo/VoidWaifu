package sync

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	GCSDefaultAPIBase  = "https://storage.googleapis.com"
	GCSDefaultTokenURL = "https://oauth2.googleapis.com/token"
	GCSDefaultScope    = "https://www.googleapis.com/auth/devstorage.read_write"
	jwtBearerGrantType = "urn:ietf:params:oauth:grant-type:jwt-bearer"
)

// GCSConfig configures the pure-Go Google Cloud Storage JSON API v1 backend.
// Supports Service Account RS256 JWT authentication (inline JSON or file path),
// OAuth2 refresh tokens, or direct bearer access tokens.
type GCSConfig struct {
	Bucket             string       `json:"bucket"`
	Prefix             string       `json:"prefix,omitempty"`
	APIBaseURL         string       `json:"api_base_url,omitempty"`
	TokenURL           string       `json:"token_url,omitempty"`
	ServiceAccountJSON string       `json:"service_account_json,omitempty"`
	ServiceAccountFile string       `json:"service_account_file,omitempty"`
	ClientID           string       `json:"client_id,omitempty"`
	ClientSecret       string       `json:"client_secret,omitempty"`
	RefreshToken       string       `json:"refresh_token,omitempty"`
	AccessToken        string       `json:"access_token,omitempty"`
	TokenExpiry        time.Time    `json:"token_expiry,omitempty"`
	HTTPClient         *http.Client `json:"-"`
}

type gcsServiceAccount struct {
	Type         string `json:"type"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	TokenURI     string `json:"token_uri"`
}

// GCSBackend implements RemoteBackend against Google Cloud Storage JSON API v1.
type GCSBackend struct {
	bucket     string
	prefix     string
	apiBaseURL string
	tokenURL   string
	httpClient *http.Client

	saEmail      string
	saKeyID      string
	saPrivateKey *rsa.PrivateKey

	clientID     string
	clientSecret string
	refreshToken string

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

func parseRSAPrivateKeyPEM(pemData string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return nil, errors.New("sync/gcs: failed to decode service account PEM private key")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("sync/gcs: PKCS#8 service account key is not RSA")
		}
		return rsaKey, nil
	}
	if rsaKey, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return rsaKey, nil
	}
	return nil, errors.New("sync/gcs: unsupported service account RSA private key format")
}

// NewGCSBackend validates cfg and constructs a GCSBackend.
func NewGCSBackend(cfg GCSConfig) (*GCSBackend, error) {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("sync/gcs: bucket is required")
	}
	apiBase := strings.TrimRight(cfg.APIBaseURL, "/")
	if apiBase == "" {
		apiBase = GCSDefaultAPIBase
	}
	tokenURL := strings.TrimRight(cfg.TokenURL, "/")
	prefix := strings.Trim(strings.ReplaceAll(cfg.Prefix, "\\", "/"), "/")

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}

	b := &GCSBackend{
		bucket:       cfg.Bucket,
		prefix:       prefix,
		apiBaseURL:   apiBase,
		tokenURL:     tokenURL,
		httpClient:   client,
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		refreshToken: cfg.RefreshToken,
		accessToken:  cfg.AccessToken,
		tokenExpiry:  cfg.TokenExpiry,
	}

	saRaw := strings.TrimSpace(cfg.ServiceAccountJSON)
	if saRaw == "" && strings.TrimSpace(cfg.ServiceAccountFile) != "" {
		data, err := os.ReadFile(cfg.ServiceAccountFile)
		if err != nil {
			return nil, fmt.Errorf("sync/gcs: read service_account_file: %w", err)
		}
		saRaw = string(data)
	}
	if saRaw != "" {
		var sa gcsServiceAccount
		if err := json.Unmarshal([]byte(saRaw), &sa); err != nil {
			return nil, fmt.Errorf("sync/gcs: parse service account JSON: %w", err)
		}
		if sa.ClientEmail == "" || sa.PrivateKey == "" {
			return nil, errors.New("sync/gcs: service account JSON missing client_email or private_key")
		}
		rsaKey, err := parseRSAPrivateKeyPEM(sa.PrivateKey)
		if err != nil {
			return nil, err
		}
		b.saEmail = sa.ClientEmail
		b.saKeyID = sa.PrivateKeyID
		b.saPrivateKey = rsaKey
		if b.tokenURL == "" {
			if sa.TokenURI != "" {
				b.tokenURL = strings.TrimRight(sa.TokenURI, "/")
			} else {
				b.tokenURL = GCSDefaultTokenURL
			}
		}
	} else {
		if b.tokenURL == "" {
			b.tokenURL = GCSDefaultTokenURL
		}
		if b.accessToken == "" && b.refreshToken == "" {
			return nil, errors.New("sync/gcs: service account key, refresh_token, or access_token is required")
		}
		if b.refreshToken != "" && b.clientID == "" {
			return nil, errors.New("sync/gcs: client_id is required when using refresh_token")
		}
	}

	return b, nil
}

// Name returns the backend identifier.
func (b *GCSBackend) Name() string {
	return "gcs"
}

func (b *GCSBackend) objectName(normKey string) string {
	if b.prefix == "" {
		return normKey
	}
	return b.prefix + "/" + normKey
}

func (b *GCSBackend) stripPrefix(objName string) (string, bool) {
	if b.prefix == "" {
		return objName, true
	}
	want := b.prefix + "/"
	if !strings.HasPrefix(objName, want) {
		return "", false
	}
	return strings.TrimPrefix(objName, want), true
}

func (b *GCSBackend) buildServiceAccountJWT(now time.Time) (string, error) {
	header := map[string]string{
		"alg": "RS256",
		"typ": "JWT",
	}
	if b.saKeyID != "" {
		header["kid"] = b.saKeyID
	}
	claims := map[string]any{
		"iss":   b.saEmail,
		"scope": GCSDefaultScope,
		"aud":   b.tokenURL,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}

	headerBytes, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(claimsBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, b.saPrivateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sync/gcs: RS256 JWT sign failed: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (b *GCSBackend) getAccessToken(ctx context.Context) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	if b.accessToken != "" {
		if b.saPrivateKey == nil && b.refreshToken == "" {
			return b.accessToken, nil
		}
		if !b.tokenExpiry.IsZero() && time.Now().Add(60*time.Second).Before(b.tokenExpiry) {
			return b.accessToken, nil
		}
	}

	form := url.Values{}
	if b.saPrivateKey != nil {
		assertion, err := b.buildServiceAccountJWT(time.Now().UTC())
		if err != nil {
			return "", err
		}
		form.Set("grant_type", jwtBearerGrantType)
		form.Set("assertion", assertion)
	} else if b.refreshToken != "" {
		form.Set("grant_type", "refresh_token")
		form.Set("client_id", b.clientID)
		if b.clientSecret != "" {
			form.Set("client_secret", b.clientSecret)
		}
		form.Set("refresh_token", b.refreshToken)
	} else {
		return "", errors.New("sync/gcs: no credentials available to obtain bearer token")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("sync/gcs: create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("sync/gcs: token request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("sync/gcs: read token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sync/gcs: token exchange HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tok OAuthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return "", fmt.Errorf("sync/gcs: decode token response: %w", err)
	}
	if tok.AccessToken == "" {
		return "", errors.New("sync/gcs: empty access_token from token endpoint")
	}
	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	b.accessToken = tok.AccessToken
	b.tokenExpiry = time.Now().Add(time.Duration(expiresIn) * time.Second)
	return b.accessToken, nil
}

// Put uploads data to GCS using JSON API v1 simple media upload.
func (b *GCSBackend) Put(ctx context.Context, key string, data []byte) error {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return err
	}
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return err
	}
	objName := b.objectName(normKey)
	endpoint := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
		b.apiBaseURL, url.PathEscape(b.bucket), url.QueryEscape(objName))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sync/gcs: upload %q: %w", normKey, err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("sync/gcs: upload %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// Get downloads an object from GCS using alt=media.
func (b *GCSBackend) Get(ctx context.Context, key string) ([]byte, error) {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return nil, err
	}
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	objName := b.objectName(normKey)
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?alt=media",
		b.apiBaseURL, url.PathEscape(b.bucket), url.PathEscape(objName))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sync/gcs: download %q: %w", normKey, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("sync/gcs: read %q: %w", normKey, readErr)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sync/gcs: download %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// Delete removes an object from GCS (404 succeeds idempotently).
func (b *GCSBackend) Delete(ctx context.Context, key string) error {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return err
	}
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return err
	}
	objName := b.objectName(normKey)
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o/%s",
		b.apiBaseURL, url.PathEscape(b.bucket), url.PathEscape(objName))

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sync/gcs: delete %q: %w", normKey, err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("sync/gcs: delete %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
}

type gcsListItem struct {
	Name    string          `json:"name"`
	Size    json.RawMessage `json:"size"`
	Updated string          `json:"updated"`
	ETag    string          `json:"etag"`
}

type gcsListResp struct {
	NextPageToken string        `json:"nextPageToken"`
	Items         []gcsListItem `json:"items"`
}

// List enumerates all GCS objects matching prefix under the configured bucket and prefix.
func (b *GCSBackend) List(ctx context.Context, prefix string) ([]RemoteObject, error) {
	normPrefix, err := normalizePrefix(prefix)
	if err != nil {
		return nil, err
	}
	fullPrefix := normPrefix
	if b.prefix != "" {
		if normPrefix == "" {
			fullPrefix = b.prefix + "/"
		} else {
			fullPrefix = b.prefix + "/" + normPrefix
		}
	}

	var objects []RemoteObject
	pageToken := ""
	for {
		token, err := b.getAccessToken(ctx)
		if err != nil {
			return nil, err
		}
		params := url.Values{}
		if fullPrefix != "" {
			params.Set("prefix", fullPrefix)
		}
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}
		endpoint := fmt.Sprintf("%s/storage/v1/b/%s/o?%s", b.apiBaseURL, url.PathEscape(b.bucket), params.Encode())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := b.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("sync/gcs: list objects: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("sync/gcs: read list response: %w", readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("sync/gcs: list HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var page gcsListResp
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("sync/gcs: decode list response: %w", err)
		}
		for _, item := range page.Items {
			logicalKey, ok := b.stripPrefix(item.Name)
			if !ok || logicalKey == "" {
				continue
			}
			if normPrefix != "" && !strings.HasPrefix(logicalKey, normPrefix) {
				continue
			}
			var modTime time.Time
			if item.Updated != "" {
				modTime, _ = time.Parse(time.RFC3339Nano, item.Updated)
			}
			objects = append(objects, RemoteObject{
				Key:     logicalKey,
				Size:    parseJSONInt64(item.Size),
				ModTime: modTime.UTC(),
				ETag:    item.ETag,
			})
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}

	sort.Slice(objects, func(i, j int) bool {
		return objects[i].Key < objects[j].Key
	})
	return objects, nil
}

// CheckHealth verifies credentials and bucket accessibility via GET /storage/v1/b/{bucket}.
func (b *GCSBackend) CheckHealth(ctx context.Context) error {
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/storage/v1/b/%s", b.apiBaseURL, url.PathEscape(b.bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sync/gcs: health check failed: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sync/gcs: health check HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
