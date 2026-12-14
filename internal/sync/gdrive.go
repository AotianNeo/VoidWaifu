package sync

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	GDriveAuthURL        = "https://accounts.google.com/o/oauth2/v2/auth"
	GDriveDefaultToken   = "https://oauth2.googleapis.com/token"
	GDriveDefaultAPIBase = "https://www.googleapis.com"
	GDriveDefaultUpload  = "https://www.googleapis.com/upload"
	GDriveDefaultScope   = "https://www.googleapis.com/auth/drive.appdata"
)

// GDriveConfig configures the pure-Go Google Drive API v3 backend.
type GDriveConfig struct {
	ClientID      string       `json:"client_id,omitempty"`
	ClientSecret  string       `json:"client_secret,omitempty"`
	RefreshToken  string       `json:"refresh_token,omitempty"`
	AccessToken   string       `json:"access_token,omitempty"`
	TokenExpiry   time.Time    `json:"token_expiry,omitempty"`
	TokenURL      string       `json:"token_url,omitempty"`
	APIBaseURL    string       `json:"api_base_url,omitempty"`
	UploadBaseURL string       `json:"upload_base_url,omitempty"`
	Space         string       `json:"space,omitempty"`     // "appDataFolder" (default) or "drive"
	FolderID      string       `json:"folder_id,omitempty"` // optional parent folder ID when Space == "drive"
	HTTPClient    *http.Client `json:"-"`
}

// OAuthTokenResponse represents an OAuth 2.0 token endpoint JSON response.
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
	Scope        string `json:"scope,omitempty"`
}

// GeneratePKCE creates an RFC 7636 PKCE verifier and S256 code challenge pair.
func GeneratePKCE() (verifier string, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("sync/gdrive: generate PKCE verifier: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// BuildOAuthURL builds a Google OAuth 2.0 PKCE authorization URL for one-click user sign-in.
func BuildOAuthURL(clientID, redirectURI, state, codeChallenge string, scopes ...string) string {
	if len(scopes) == 0 {
		scopes = []string{GDriveDefaultScope}
	}
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")
	if state != "" {
		q.Set("state", state)
	}
	if codeChallenge != "" {
		q.Set("code_challenge", codeChallenge)
		q.Set("code_challenge_method", "S256")
	}
	return GDriveAuthURL + "?" + q.Encode()
}

// ExchangeAuthCode exchanges an OAuth 2.0 authorization code (with PKCE verifier) for tokens.
func ExchangeAuthCode(ctx context.Context, cfg GDriveConfig, code, redirectURI, codeVerifier string) (*OAuthTokenResponse, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("sync/gdrive: authorization code is required")
	}
	tokenURL := strings.TrimRight(cfg.TokenURL, "/")
	if tokenURL == "" {
		tokenURL = GDriveDefaultToken
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", cfg.ClientID)
	if cfg.ClientSecret != "" {
		form.Set("client_secret", cfg.ClientSecret)
	}
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}
	if codeVerifier != "" {
		form.Set("code_verifier", codeVerifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("sync/gdrive: create token exchange request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sync/gdrive: token exchange failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("sync/gdrive: read token exchange response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sync/gdrive: token exchange HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tok OAuthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("sync/gdrive: decode token exchange response: %w", err)
	}
	if tok.AccessToken == "" {
		return nil, errors.New("sync/gdrive: empty access_token in OAuth response")
	}
	return &tok, nil
}

// LoopbackOAuthServer listens on an ephemeral 127.0.0.1 loopback port to receive
// the Google OAuth 2.0 authorization code redirect with CSRF state verification.
type LoopbackOAuthServer struct {
	listener    net.Listener
	server      *http.Server
	redirectURI string
	resultCh    chan loopbackOAuthResult
	once        sync.Once
}

type loopbackOAuthResult struct {
	code string
	err  error
}

// NewLoopbackOAuthServer starts a localhost-only OAuth2 redirect listener on 127.0.0.1:0.
func NewLoopbackOAuthServer(expectedState string) (*LoopbackOAuthServer, error) {
	if strings.TrimSpace(expectedState) == "" {
		return nil, errors.New("sync/gdrive: non-empty OAuth state is required for loopback callback")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("sync/gdrive: listen loopback callback: %w", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	s := &LoopbackOAuthServer{
		listener:    ln,
		redirectURI: fmt.Sprintf("http://127.0.0.1:%d/oauth2/callback", addr.Port),
		resultCh:    make(chan loopbackOAuthResult, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/oauth2/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if errParam := q.Get("error"); errParam != "" {
			s.deliver(loopbackOAuthResult{err: fmt.Errorf("sync/gdrive: OAuth error %q", errParam)})
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("VoidWaifu Google Drive authorization was denied. You may close this tab."))
			return
		}
		gotState := q.Get("state")
		if subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
			s.deliver(loopbackOAuthResult{err: errors.New("sync/gdrive: OAuth state mismatch")})
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Invalid OAuth state parameter. Authorization aborted."))
			return
		}
		code := q.Get("code")
		if code == "" {
			s.deliver(loopbackOAuthResult{err: errors.New("sync/gdrive: missing authorization code in callback")})
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Missing authorization code."))
			return
		}
		s.deliver(loopbackOAuthResult{code: code})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("VoidWaifu Google Drive connected successfully. You may close this browser tab."))
	})

	s.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = s.server.Serve(ln)
	}()
	return s, nil
}

func (s *LoopbackOAuthServer) deliver(res loopbackOAuthResult) {
	s.once.Do(func() {
		s.resultCh <- res
	})
}

// RedirectURI returns the bound http://127.0.0.1:<port>/oauth2/callback URI.
func (s *LoopbackOAuthServer) RedirectURI() string {
	return s.redirectURI
}

// Wait blocks until an authorization code is received, an error occurs, or ctx is canceled.
func (s *LoopbackOAuthServer) Wait(ctx context.Context) (string, error) {
	select {
	case res := <-s.resultCh:
		return res.code, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Close shuts down the loopback callback server.
func (s *LoopbackOAuthServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.server.Shutdown(ctx)
}

// GDriveBackend implements RemoteBackend against Google Drive API v3 using pure Go stdlib HTTP.
type GDriveBackend struct {
	clientID      string
	clientSecret  string
	refreshToken  string
	tokenURL      string
	apiBaseURL    string
	uploadBaseURL string
	space         string
	folderID      string
	httpClient    *http.Client

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time

	cacheMu sync.RWMutex
	idCache map[string]string
}

// NewGDriveBackend validates cfg and constructs a GDriveBackend.
func NewGDriveBackend(cfg GDriveConfig) (*GDriveBackend, error) {
	if cfg.AccessToken == "" && cfg.RefreshToken == "" {
		return nil, errors.New("sync/gdrive: either refresh_token or access_token is required")
	}
	if cfg.RefreshToken != "" && cfg.ClientID == "" {
		return nil, errors.New("sync/gdrive: client_id is required when using refresh_token")
	}
	tokenURL := strings.TrimRight(cfg.TokenURL, "/")
	if tokenURL == "" {
		tokenURL = GDriveDefaultToken
	}
	apiBase := strings.TrimRight(cfg.APIBaseURL, "/")
	if apiBase == "" {
		apiBase = GDriveDefaultAPIBase
	}
	uploadBase := strings.TrimRight(cfg.UploadBaseURL, "/")
	if uploadBase == "" {
		uploadBase = GDriveDefaultUpload
	}
	space := cfg.Space
	if space == "" {
		space = "appDataFolder"
	}
	if space != "appDataFolder" && space != "drive" {
		return nil, fmt.Errorf("sync/gdrive: invalid space %q (must be appDataFolder or drive)", space)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &GDriveBackend{
		clientID:      cfg.ClientID,
		clientSecret:  cfg.ClientSecret,
		refreshToken:  cfg.RefreshToken,
		tokenURL:      tokenURL,
		apiBaseURL:    apiBase,
		uploadBaseURL: uploadBase,
		space:         space,
		folderID:      cfg.FolderID,
		httpClient:    client,
		accessToken:   cfg.AccessToken,
		tokenExpiry:   cfg.TokenExpiry,
		idCache:       make(map[string]string),
	}, nil
}

// Name returns the backend identifier.
func (b *GDriveBackend) Name() string {
	return "gdrive"
}

func (b *GDriveBackend) parentID() string {
	if b.space == "appDataFolder" {
		return "appDataFolder"
	}
	return b.folderID
}

func (b *GDriveBackend) getAccessToken(ctx context.Context) (string, error) {
	b.tokenMu.Lock()
	defer b.tokenMu.Unlock()

	if b.accessToken != "" {
		if b.refreshToken == "" {
			return b.accessToken, nil
		}
		if !b.tokenExpiry.IsZero() && time.Now().Add(60*time.Second).Before(b.tokenExpiry) {
			return b.accessToken, nil
		}
	}
	if b.refreshToken == "" {
		return "", errors.New("sync/gdrive: no valid access_token or refresh_token available")
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", b.clientID)
	if b.clientSecret != "" {
		form.Set("client_secret", b.clientSecret)
	}
	form.Set("refresh_token", b.refreshToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("sync/gdrive: build token refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("sync/gdrive: token refresh request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("sync/gdrive: read token refresh body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sync/gdrive: token refresh HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tok OAuthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return "", fmt.Errorf("sync/gdrive: decode token refresh response: %w", err)
	}
	if tok.AccessToken == "" {
		return "", errors.New("sync/gdrive: token endpoint returned empty access_token")
	}
	expiresIn := tok.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	b.accessToken = tok.AccessToken
	b.tokenExpiry = time.Now().Add(time.Duration(expiresIn) * time.Second)
	return b.accessToken, nil
}

func escapeDriveQuery(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return s
}

type driveFileItem struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Size         json.RawMessage `json:"size"`
	ModifiedTime string          `json:"modifiedTime"`
	MD5Checksum  string          `json:"md5Checksum"`
}

type driveFileListResp struct {
	NextPageToken string          `json:"nextPageToken"`
	Files         []driveFileItem `json:"files"`
}

func parseJSONInt64(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return parsed
		}
	}
	return 0
}

func (b *GDriveBackend) cachedID(key string) (string, bool) {
	b.cacheMu.RLock()
	id, ok := b.idCache[key]
	b.cacheMu.RUnlock()
	return id, ok
}

func (b *GDriveBackend) setCachedID(key, id string) {
	b.cacheMu.Lock()
	b.idCache[key] = id
	b.cacheMu.Unlock()
}

func (b *GDriveBackend) evictCachedID(key string) {
	b.cacheMu.Lock()
	delete(b.idCache, key)
	b.cacheMu.Unlock()
}

func (b *GDriveBackend) findFileID(ctx context.Context, normKey string, bypassCache bool) (string, bool, error) {
	if !bypassCache {
		if id, ok := b.cachedID(normKey); ok {
			return id, true, nil
		}
	}
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return "", false, err
	}

	qParts := []string{
		fmt.Sprintf("name = '%s'", escapeDriveQuery(normKey)),
		"trashed = false",
	}
	if parent := b.parentID(); parent != "" {
		qParts = append(qParts, fmt.Sprintf("'%s' in parents", escapeDriveQuery(parent)))
	}

	params := url.Values{}
	params.Set("spaces", b.space)
	params.Set("q", strings.Join(qParts, " and "))
	params.Set("fields", "files(id,name)")
	params.Set("pageSize", "10")

	endpoint := b.apiBaseURL + "/drive/v3/files?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("sync/gdrive: find file %q: %w", normKey, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", false, err
	}
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("sync/gdrive: find file %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var list driveFileListResp
	if err := json.Unmarshal(body, &list); err != nil {
		return "", false, fmt.Errorf("sync/gdrive: decode find response: %w", err)
	}
	for _, f := range list.Files {
		if f.Name == normKey && f.ID != "" {
			b.setCachedID(normKey, f.ID)
			return f.ID, true, nil
		}
	}
	return "", false, nil
}

func (b *GDriveBackend) uploadMultipart(ctx context.Context, method, endpoint string, metadata map[string]any, data []byte) (int, string, []byte, error) {
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return 0, "", nil, err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metaPart, err := mw.CreatePart(metaHeader)
	if err != nil {
		return 0, "", nil, err
	}
	metaJSON, err := json.Marshal(metadata)
	if err != nil {
		return 0, "", nil, err
	}
	if _, err := metaPart.Write(metaJSON); err != nil {
		return 0, "", nil, err
	}

	mediaHeader := make(textproto.MIMEHeader)
	mediaHeader.Set("Content-Type", "application/octet-stream")
	mediaPart, err := mw.CreatePart(mediaHeader)
	if err != nil {
		return 0, "", nil, err
	}
	if _, err := mediaPart.Write(data); err != nil {
		return 0, "", nil, err
	}
	if err := mw.Close(); err != nil {
		return 0, "", nil, err
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(buf.Bytes()))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, "", nil, err
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		var item driveFileItem
		_ = json.Unmarshal(body, &item)
		return resp.StatusCode, item.ID, body, nil
	}
	return resp.StatusCode, "", body, nil
}

// Put creates or updates an encrypted object in Google Drive using multipart upload.
func (b *GDriveBackend) Put(ctx context.Context, key string, data []byte) error {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return err
	}
	fileID, found, err := b.findFileID(ctx, normKey, false)
	if err != nil {
		return err
	}

	if found {
		endpoint := fmt.Sprintf("%s/drive/v3/files/%s?uploadType=multipart&fields=id", b.uploadBaseURL, url.PathEscape(fileID))
		status, returnedID, body, err := b.uploadMultipart(ctx, http.MethodPatch, endpoint, map[string]any{"name": normKey}, data)
		if err != nil {
			return fmt.Errorf("sync/gdrive: update %q: %w", normKey, err)
		}
		if status == http.StatusOK {
			if returnedID != "" {
				b.setCachedID(normKey, returnedID)
			}
			return nil
		}
		if status != http.StatusNotFound {
			return fmt.Errorf("sync/gdrive: update %q HTTP %d: %s", normKey, status, strings.TrimSpace(string(body)))
		}
		// Cached ID was stale; evict and fall through to create.
		b.evictCachedID(normKey)
	}

	meta := map[string]any{"name": normKey}
	if parent := b.parentID(); parent != "" {
		meta["parents"] = []string{parent}
	}
	endpoint := fmt.Sprintf("%s/drive/v3/files?uploadType=multipart&fields=id", b.uploadBaseURL)
	status, returnedID, body, err := b.uploadMultipart(ctx, http.MethodPost, endpoint, meta, data)
	if err != nil {
		return fmt.Errorf("sync/gdrive: create %q: %w", normKey, err)
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return fmt.Errorf("sync/gdrive: create %q HTTP %d: %s", normKey, status, strings.TrimSpace(string(body)))
	}
	if returnedID != "" {
		b.setCachedID(normKey, returnedID)
	}
	return nil
}

// Get downloads the raw encrypted bytes of key from Google Drive.
func (b *GDriveBackend) Get(ctx context.Context, key string) ([]byte, error) {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		fileID, found, err := b.findFileID(ctx, normKey, attempt > 0)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrNotFound
		}
		token, err := b.getAccessToken(ctx)
		if err != nil {
			return nil, err
		}
		endpoint := fmt.Sprintf("%s/drive/v3/files/%s?alt=media", b.apiBaseURL, url.PathEscape(fileID))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := b.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("sync/gdrive: download %q: %w", normKey, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("sync/gdrive: read %q: %w", normKey, readErr)
		}
		if resp.StatusCode == http.StatusOK {
			return body, nil
		}
		if resp.StatusCode == http.StatusNotFound {
			b.evictCachedID(normKey)
			continue
		}
		return nil, fmt.Errorf("sync/gdrive: download %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil, ErrNotFound
}

// Delete deletes key from Google Drive if present.
func (b *GDriveBackend) Delete(ctx context.Context, key string) error {
	normKey, err := normalizeRemoteKey(key)
	if err != nil {
		return err
	}
	fileID, found, err := b.findFileID(ctx, normKey, false)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/drive/v3/files/%s", b.apiBaseURL, url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sync/gdrive: delete %q: %w", normKey, err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	b.evictCachedID(normKey)

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("sync/gdrive: delete %q HTTP %d: %s", normKey, resp.StatusCode, strings.TrimSpace(string(body)))
}

// List enumerates all Drive files in the configured space/parent matching prefix.
func (b *GDriveBackend) List(ctx context.Context, prefix string) ([]RemoteObject, error) {
	normPrefix, err := normalizePrefix(prefix)
	if err != nil {
		return nil, err
	}

	qParts := []string{"trashed = false"}
	if parent := b.parentID(); parent != "" {
		qParts = append(qParts, fmt.Sprintf("'%s' in parents", escapeDriveQuery(parent)))
	}

	var objects []RemoteObject
	pageToken := ""
	for {
		token, err := b.getAccessToken(ctx)
		if err != nil {
			return nil, err
		}
		params := url.Values{}
		params.Set("spaces", b.space)
		params.Set("q", strings.Join(qParts, " and "))
		params.Set("fields", "nextPageToken,files(id,name,size,modifiedTime,md5Checksum)")
		params.Set("pageSize", "1000")
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}

		endpoint := b.apiBaseURL + "/drive/v3/files?" + params.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := b.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("sync/gdrive: list files: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("sync/gdrive: read list response: %w", readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("sync/gdrive: list HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var page driveFileListResp
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("sync/gdrive: decode list response: %w", err)
		}
		for _, f := range page.Files {
			if f.ID != "" && f.Name != "" {
				b.setCachedID(f.Name, f.ID)
			}
			if normPrefix != "" && !strings.HasPrefix(f.Name, normPrefix) {
				continue
			}
			var modTime time.Time
			if f.ModifiedTime != "" {
				modTime, _ = time.Parse(time.RFC3339Nano, f.ModifiedTime)
			}
			objects = append(objects, RemoteObject{
				Key:     f.Name,
				Size:    parseJSONInt64(f.Size),
				ModTime: modTime.UTC(),
				ETag:    f.MD5Checksum,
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

// CheckHealth verifies OAuth2 authentication and Drive API connectivity.
func (b *GDriveBackend) CheckHealth(ctx context.Context) error {
	token, err := b.getAccessToken(ctx)
	if err != nil {
		return err
	}
	params := url.Values{}
	params.Set("spaces", b.space)
	params.Set("pageSize", "1")
	params.Set("fields", "files(id)")
	endpoint := b.apiBaseURL + "/drive/v3/files?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("sync/gdrive: health check failed: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sync/gdrive: health check HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
