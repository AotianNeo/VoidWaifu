package server

import (
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"

	"voidwaifu/internal/config"
)

const (
	// Tavern Helper loads these scripts in its panel and userscript frames.
	cspHeaderValue = "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval' blob: " +
		"https://testingcf.jsdelivr.net/npm/vue/dist/vue.runtime.global.prod.min.js " +
		"https://testingcf.jsdelivr.net/npm/vue-router/dist/vue-router.global.prod.min.js " +
		"https://testingcf.jsdelivr.net/gh/N0VI028/JS-Slash-Runner/src/iframe/node_modules/log.js; " +
		"frame-src 'self' blob: data:; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' data: blob:; " +
		"connect-src 'self' http: https: ws: wss:; object-src 'none'; frame-ancestors 'none'; base-uri 'self'"
	allowedMethods       = "GET, POST, HEAD, OPTIONS"
	pluginAllowedMethods = "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS"
)

var (
	brotliWriterPool = sync.Pool{
		New: func() any {
			return brotli.NewWriterLevel(io.Discard, 4)
		},
	}
	gzipWriterPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return w
		},
	}
)

// SecurityHeaders applies strict security response headers and enforces the HTTP method allow-list.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Content-Security-Policy", cspHeaderValue)

		switch r.Method {
		case http.MethodGet, http.MethodPost, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
		case http.MethodPut, http.MethodPatch, http.MethodDelete:
			if strings.HasPrefix(r.URL.Path, "/api/plugins/") {
				next.ServeHTTP(w, r)
				return
			}
			h.Set("Allow", allowedMethods)
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		default:
			if strings.HasPrefix(r.URL.Path, "/api/plugins/") {
				h.Set("Allow", pluginAllowedMethods)
			} else {
				h.Set("Allow", allowedMethods)
			}
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	})
}

// IPWhitelist restricts access to configured client IPs and CIDR prefixes when cfg.WhitelistMode is enabled.
func IPWhitelist(cfg *config.Config) func(http.Handler) http.Handler {
	if cfg == nil || !cfg.WhitelistMode {
		return func(next http.Handler) http.Handler { return next }
	}

	allowedAddrs := make([]netip.Addr, 0, len(cfg.Whitelist)+2)
	allowedPrefixes := make([]netip.Prefix, 0)

	for _, raw := range cfg.Whitelist {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.EqualFold(entry, "localhost") {
			allowedAddrs = append(allowedAddrs, netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1"))
			continue
		}
		if strings.Contains(entry, "/") {
			if p, err := netip.ParsePrefix(entry); err == nil {
				allowedPrefixes = append(allowedPrefixes, p)
				// Also support IPv4-mapped IPv6 CIDR prefixes against unmapped IPv4 addresses.
				if p.Addr().Is4In6() && p.Bits() >= 96 {
					v4Prefix := netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
					allowedPrefixes = append(allowedPrefixes, v4Prefix)
				}
			}
			continue
		}
		trimmed := strings.Trim(entry, "[]")
		if addr, err := netip.ParseAddr(trimmed); err == nil {
			allowedAddrs = append(allowedAddrs, addr.WithZone("").Unmap())
		}
	}

	isAllowed := func(addr netip.Addr) bool {
		unmapped := addr.WithZone("").Unmap()
		for _, a := range allowedAddrs {
			if unmapped == a {
				return true
			}
		}
		for _, p := range allowedPrefixes {
			if p.Contains(unmapped) || p.Contains(addr) {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addr, ok := extractClientAddr(r.RemoteAddr)
			if !ok || !isAllowed(addr) {
				writeJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// BasicAuth validates HTTP Basic credentials in constant time when enabled in config.
// Credentials are never logged.
func BasicAuth(cfg *config.Config) func(http.Handler) http.Handler {
	if cfg == nil || !cfg.BasicAuthMode || cfg.BasicAuthUser.Username == "" || cfg.BasicAuthUser.Password == "" {
		return func(next http.Handler) http.Handler { return next }
	}

	expectedUserHash := sha256.Sum256([]byte(cfg.BasicAuthUser.Username))
	expectedPassHash := sha256.Sum256([]byte(cfg.BasicAuthUser.Password))

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			if !ok {
				w.Header().Set("WWW-Authenticate", `Basic realm="VoidWaifu"`)
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			userHash := sha256.Sum256([]byte(user))
			passHash := sha256.Sum256([]byte(pass))
			userOK := subtle.ConstantTimeCompare(userHash[:], expectedUserHash[:]) == 1
			passOK := subtle.ConstantTimeCompare(passHash[:], expectedPassHash[:]) == 1
			if !userOK || !passOK {
				w.Header().Set("WWW-Authenticate", `Basic realm="VoidWaifu"`)
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CSRFGuard protects mutating /api/* endpoints against cross-origin browser requests.
// Accepts requests that either provide X-VoidWaifu-Client: 1 or have a same-host Origin/Referer
// (or empty Origin/Referer for non-browser CLI clients, unless Sec-Fetch-Site is cross-site).
func CSRFGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isMutating := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete
		if isMutating && strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Header.Get("X-VoidWaifu-Client") != "1" {
				origin := strings.TrimSpace(r.Header.Get("Origin"))
				referer := strings.TrimSpace(r.Header.Get("Referer"))

				if origin != "" {
					if !isSameOriginHeader(origin, r.Host) {
						writeJSONError(w, http.StatusForbidden, "csrf validation failed")
						return
					}
				} else if referer != "" {
					if !isSameOriginHeader(referer, r.Host) {
						writeJSONError(w, http.StatusForbidden, "csrf validation failed")
						return
					}
				} else if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
					writeJSONError(w, http.StatusForbidden, "csrf validation failed")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isSameOriginHeader(headerVal, reqHost string) bool {
	if strings.EqualFold(headerVal, "null") {
		return false
	}
	u, err := url.Parse(headerVal)
	if err != nil || u.Host == "" {
		return false
	}
	return normalizeHostForScheme(u.Scheme, u.Host) == normalizeHostForScheme(u.Scheme, reqHost)
}

func normalizeHostForScheme(scheme, hostport string) string {
	h := strings.ToLower(strings.TrimSpace(hostport))
	switch strings.ToLower(scheme) {
	case "http":
		h = strings.TrimSuffix(h, ":80")
	case "https":
		h = strings.TrimSuffix(h, ":443")
	}
	return h
}

type rateBucket struct {
	tokens   float64
	lastSeen time.Time
}

// RateLimiter implements a lightweight per-IP token bucket with lazy periodic eviction.
type RateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*rateBucket
	rate      float64
	burst     float64
	lastEvict time.Time
}

// NewRateLimiter creates a per-IP token-bucket rate limiter.
// Defaults to 300 req/s with burst 600 if non-positive values are provided.
func NewRateLimiter(ratePerSec, burst float64) *RateLimiter {
	if ratePerSec <= 0 {
		ratePerSec = 300
	}
	if burst <= 0 {
		burst = 600
	}
	return &RateLimiter{
		buckets:   make(map[string]*rateBucket, 64),
		rate:      ratePerSec,
		burst:     burst,
		lastEvict: time.Now(),
	}
}

// Allow reports whether a request from key is permitted at the current instant.
func (rl *RateLimiter) Allow(key string) bool {
	now := time.Now()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if now.Sub(rl.lastEvict) > 2*time.Minute || len(rl.buckets) > 4096 {
		for k, b := range rl.buckets {
			if now.Sub(b.lastSeen) > 5*time.Minute {
				delete(rl.buckets, k)
			}
		}
		rl.lastEvict = now
	}

	b, ok := rl.buckets[key]
	if !ok {
		rl.buckets[key] = &rateBucket{
			tokens:   rl.burst - 1,
			lastSeen: now,
		}
		return true
	}

	if elapsed := now.Sub(b.lastSeen).Seconds(); elapsed > 0 {
		b.tokens += elapsed * rl.rate
		if b.tokens > rl.burst {
			b.tokens = rl.burst
		}
	}
	b.lastSeen = now

	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// Middleware wraps an http.Handler with per-IP rate limiting.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := clientIPKey(r.RemoteAddr)
		if !rl.Allow(key) {
			w.Header().Set("Retry-After", "1")
			writeJSONError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// CompressionMiddleware transparently compresses eligible HTTP responses using Brotli (level 4) or Gzip (BestSpeed).
// Explicitly skips SSE endpoints (/api/v1/generate, text/event-stream), image/binary endpoints, HEAD requests,
// and responses that are already pre-compressed.
func CompressionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldSkipCompressionPath(r) {
			next.ServeHTTP(w, r)
			return
		}

		enc := negotiateEncoding(r.Header.Get("Accept-Encoding"))
		if enc == "" {
			next.ServeHTTP(w, r)
			return
		}

		appendVary(w.Header(), "Accept-Encoding")
		crw := &compressResponseWriter{
			ResponseWriter: w,
			encoding:       enc,
		}
		defer crw.Close()
		next.ServeHTTP(crw, r)
	})
}

func shouldSkipCompressionPath(r *http.Request) bool {
	if r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	p := strings.ToLower(r.URL.Path)
	if p == "/api/backends/chat-completions/generate" || p == "/api/v1/chat/completions" || p == "/api/v1/generate" || p == "/api/v1/chat/generate" || p == "/api/v1/agent/run" || p == "/api/v1/events" ||
		(strings.HasPrefix(p, "/api/v1/rooms/") && strings.HasSuffix(p, "/run")) {
		return true
	}
	for _, suffix := range []string{
		"/avatar", "/thumb", "/export",
		".png", ".jpg", ".jpeg", ".webp", ".gif", ".ico", ".woff2", ".zip", ".gz", ".br",
	} {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// negotiateEncoding selects "br" or "gzip" from an Accept-Encoding header, preferring "br" on equal quality.
func negotiateEncoding(header string) string {
	if header == "" {
		return ""
	}
	var brQ, gzipQ float64
	brSet, gzipSet := false, false

	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segs := strings.Split(part, ";")
		name := strings.ToLower(strings.TrimSpace(segs[0]))
		if name != "br" && name != "gzip" {
			continue
		}
		q := 1.0
		for _, param := range segs[1:] {
			param = strings.TrimSpace(param)
			if strings.HasPrefix(strings.ToLower(param), "q=") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil {
					q = parsed
				}
			}
		}
		if name == "br" {
			brQ = q
			brSet = true
		} else {
			gzipQ = q
			gzipSet = true
		}
	}

	if brSet && brQ > 0 && (!gzipSet || brQ >= gzipQ) {
		return "br"
	}
	if gzipSet && gzipQ > 0 {
		return "gzip"
	}
	return ""
}

type compressResponseWriter struct {
	http.ResponseWriter
	encoding    string
	bw          *brotli.Writer
	gw          *gzip.Writer
	wroteHeader bool
	passthrough bool
}

func (c *compressResponseWriter) initWriter(statusCode int, sniffBytes []byte) {
	if c.wroteHeader {
		return
	}
	c.wroteHeader = true

	h := c.Header()
	if statusCode < 200 || statusCode == http.StatusNoContent || statusCode == http.StatusNotModified {
		c.passthrough = true
		c.ResponseWriter.WriteHeader(statusCode)
		return
	}
	if h.Get("Content-Encoding") != "" {
		c.passthrough = true
		c.ResponseWriter.WriteHeader(statusCode)
		return
	}

	ct := strings.ToLower(h.Get("Content-Type"))
	if ct == "" && len(sniffBytes) > 0 {
		detected := http.DetectContentType(sniffBytes)
		h.Set("Content-Type", detected)
		ct = strings.ToLower(detected)
	}

	if isNonCompressibleContentType(ct) {
		c.passthrough = true
		c.ResponseWriter.WriteHeader(statusCode)
		return
	}

	h.Del("Content-Length")
	h.Set("Content-Encoding", c.encoding)

	switch c.encoding {
	case "br":
		bw := brotliWriterPool.Get().(*brotli.Writer)
		bw.Reset(c.ResponseWriter)
		c.bw = bw
	case "gzip":
		gw := gzipWriterPool.Get().(*gzip.Writer)
		gw.Reset(c.ResponseWriter)
		c.gw = gw
	default:
		c.passthrough = true
	}

	c.ResponseWriter.WriteHeader(statusCode)
}

func isNonCompressibleContentType(ct string) bool {
	if ct == "" {
		return false
	}
	if strings.HasPrefix(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "audio/") ||
		strings.HasPrefix(ct, "application/octet-stream") ||
		strings.HasPrefix(ct, "application/zip") ||
		strings.HasPrefix(ct, "application/gzip") {
		return true
	}
	if strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "image/svg+xml") {
		return true
	}
	return false
}

func (c *compressResponseWriter) WriteHeader(statusCode int) {
	c.initWriter(statusCode, nil)
}

func (c *compressResponseWriter) Write(p []byte) (int, error) {
	if !c.wroteHeader {
		c.initWriter(http.StatusOK, p)
	}
	if c.passthrough {
		return c.ResponseWriter.Write(p)
	}
	if c.bw != nil {
		return c.bw.Write(p)
	}
	if c.gw != nil {
		return c.gw.Write(p)
	}
	return c.ResponseWriter.Write(p)
}

func (c *compressResponseWriter) Flush() {
	if c.bw != nil {
		_ = c.bw.Flush()
	}
	if c.gw != nil {
		_ = c.gw.Flush()
	}
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *compressResponseWriter) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}

func (c *compressResponseWriter) Close() {
	if c.bw != nil {
		_ = c.bw.Close()
		c.bw.Reset(io.Discard)
		brotliWriterPool.Put(c.bw)
		c.bw = nil
	}
	if c.gw != nil {
		_ = c.gw.Close()
		c.gw.Reset(io.Discard)
		gzipWriterPool.Put(c.gw)
		c.gw = nil
	}
}

func appendVary(h http.Header, value string) {
	existing := h.Values("Vary")
	for _, v := range existing {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}

func extractClientAddr(remoteAddr string) (netip.Addr, bool) {
	host := strings.TrimSpace(remoteAddr)
	if host == "" {
		return netip.Addr{}, false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.WithZone("").Unmap(), true
}

func clientIPKey(remoteAddr string) string {
	if addr, ok := extractClientAddr(remoteAddr); ok {
		return addr.String()
	}
	return remoteAddr
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": msg})
}
