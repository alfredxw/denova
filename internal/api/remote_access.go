package api

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/protocol"

	"denova/config"
)

const (
	browserSessionLifetime = 30 * 24 * time.Hour
	pairingLinkLifetime    = 5 * time.Minute
	loginRateLimitWindow   = time.Minute
	loginRateLimitMaxFails = 10
	loginMaxConcurrentAuth = 4
	loginRateLimitMaxKeys  = 1024
)

type loginLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	sem      chan struct{}
	now      func() time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{
		failures: map[string][]time.Time{},
		sem:      make(chan struct{}, loginMaxConcurrentAuth),
		now:      time.Now,
	}
}

func (l *loginLimiter) keyFor(clientIP string) string {
	if k := strings.TrimSpace(clientIP); k != "" {
		return k
	}
	return "unknown"
}

func (l *loginLimiter) allow(clientIP string) (bool, time.Duration) {
	now := l.now()
	cutoff := now.Add(-loginRateLimitWindow)
	key := l.keyFor(clientIP)
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := pruneTimestamps(l.failures[key], cutoff)
	if len(kept) == 0 {
		delete(l.failures, key)
		return true, 0
	}
	l.failures[key] = kept
	if len(kept) >= loginRateLimitMaxFails {
		retryAfter := kept[0].Add(loginRateLimitWindow).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}
	return true, 0
}

func (l *loginLimiter) acquire() (func(), bool) {
	select {
	case l.sem <- struct{}{}:
		return func() { <-l.sem }, true
	default:
		return nil, false
	}
}

func (l *loginLimiter) recordFailure(clientIP string) {
	now := l.now()
	cutoff := now.Add(-loginRateLimitWindow)
	key := l.keyFor(clientIP)
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.failures[key]; !exists && len(l.failures) >= loginRateLimitMaxKeys {
		for k, times := range l.failures {
			if pruned := pruneTimestamps(times, cutoff); len(pruned) == 0 {
				delete(l.failures, k)
			} else {
				l.failures[k] = pruned
			}
		}
		if len(l.failures) >= loginRateLimitMaxKeys {
			var oldestKey string
			var oldestTime time.Time
			for k, times := range l.failures {
				if len(times) == 0 {
					delete(l.failures, k)
					continue
				}
				last := times[len(times)-1]
				if oldestKey == "" || last.Before(oldestTime) {
					oldestKey, oldestTime = k, last
				}
			}
			if oldestKey != "" {
				delete(l.failures, oldestKey)
			}
		}
	}
	l.failures[key] = append(pruneTimestamps(l.failures[key], cutoff), now)
}

func (l *loginLimiter) clear(clientIP string) {
	l.mu.Lock()
	delete(l.failures, l.keyFor(clientIP))
	l.mu.Unlock()
}

func pruneTimestamps(times []time.Time, cutoff time.Time) []time.Time {
	idx := 0
	for idx < len(times) && !times[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return times
	}
	if idx >= len(times) {
		return nil
	}
	return append([]time.Time(nil), times[idx:]...)
}

var errPairingInvalid = errors.New("pairing link is invalid or expired")

type browserSession struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"password_hash"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (s browserSession) valid(access config.RemoteAccessConfig, now time.Time) bool {
	return access.AllowLANAccess && s.Username == access.Username && s.PasswordHash == access.PasswordHash && now.Before(s.ExpiresAt)
}

type browserSessions struct {
	mu            sync.Mutex
	path          string
	sessions      map[string]browserSession
	loadErr       error
	pairingDigest string
	pairing       browserSession
}

func newBrowserSessions(dataDir string) *browserSessions {
	s := &browserSessions{path: filepath.Join(dataDir, "remote-access-sessions.json"), sessions: map[string]browserSession{}}
	if dataDir == "" {
		s.loadErr = errors.New("remote access data directory is required")
	} else if data, err := os.ReadFile(s.path); err == nil {
		if err = json.Unmarshal(data, &s.sessions); err == nil && s.sessions == nil {
			err = errors.New("invalid browser session store")
		}
		s.loadErr = err
	} else if !errors.Is(err, os.ErrNotExist) {
		s.loadErr = err
	}
	return s
}

func browserTokenDigest(token string) string {
	d := sha256.Sum256([]byte(token))
	return hex.EncodeToString(d[:])
}

func (s *browserSessions) authorized(token string, access config.RemoteAccessConfig) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[browserTokenDigest(token)]
	return s.loadErr == nil && token != "" && ok && sess.valid(access, time.Now())
}

func (s *browserSessions) issue(access config.RemoteAccessConfig) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(access)
}

func (s *browserSessions) issueLocked(access config.RemoteAccessConfig) (string, error) {
	if s.loadErr != nil {
		return "", s.loadErr
	}
	token, now, next := rand.Text(), time.Now(), map[string]browserSession{}
	for d, sess := range s.sessions {
		if sess.valid(access, now) {
			next[d] = sess
		}
	}
	next[browserTokenDigest(token)] = browserSession{access.Username, access.PasswordHash, now.Add(browserSessionLifetime)}
	if err := s.save(next); err != nil {
		return "", err
	}
	return token, nil
}

func (s *browserSessions) revoke(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	digest := browserTokenDigest(token)
	if _, ok := s.sessions[digest]; !ok {
		return nil
	}
	next := maps.Clone(s.sessions)
	delete(next, digest)
	return s.save(next)
}

func (s *browserSessions) createPairing(access config.RemoteAccessConfig) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return "", s.loadErr
	}
	token := rand.Text()
	s.pairingDigest = browserTokenDigest(token)
	s.pairing = browserSession{access.Username, access.PasswordHash, time.Now().Add(pairingLinkLifetime)}
	return token, nil
}

func (s *browserSessions) exchangePairing(token string, access config.RemoteAccessConfig) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token == "" || s.pairingDigest != browserTokenDigest(token) || !s.pairing.valid(access, time.Now()) {
		return "", errPairingInvalid
	}
	cred, err := s.issueLocked(access)
	if err == nil {
		s.pairingDigest = ""
	}
	return cred, err
}

func (s *browserSessions) save(next map[string]browserSession) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".remote-access-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	for _, fn := range []func() error{
		func() error { return f.Chmod(0o600) },
		func() error { _, err := f.Write(data); return err },
		f.Sync,
	} {
		if err = fn(); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(name, s.path); err == nil {
		s.sessions = next
	}
	return err
}

// remoteAccessGate owns browser authentication and origin enforcement for one server.
type remoteAccessGate struct {
	desktopToken, desktopOrigin, cookieName string
	config                                  func() config.RemoteAccessConfig
	sessions                                *browserSessions
	limiter                                 *loginLimiter
	port                                    int
	listeningLAN                            bool
}

func newRemoteAccessGate(readConfig func() config.RemoteAccessConfig, port string) *remoteAccessGate {
	access := readConfig()
	number, _ := strconv.Atoi(port)
	return &remoteAccessGate{
		config: readConfig, sessions: newBrowserSessions(access.DataDir), limiter: newLoginLimiter(),
		cookieName: "denova_session_" + port, port: number, listeningLAN: access.AllowLANAccess,
	}
}

func (g *remoteAccessGate) middleware(ctx context.Context, c *app.RequestContext) {
	c.Response.Header.Set("Cross-Origin-Resource-Policy", "same-origin")
	ws := strings.EqualFold(string(c.GetHeader("Upgrade")), "websocket")
	accessInfo := classifyClientAccess(c)
	if g.desktopToken != "" && isLocalClientIP(directClientIP(c)) && !accessInfo.isProxied && string(c.GetHeader("Origin")) == g.desktopOrigin {
		authed := subtle.ConstantTimeCompare(c.GetHeader("X-Denova-Desktop"), []byte(g.desktopToken)) == 1
		parts := strings.Split(string(c.Path()), "/")
		termWS := ws && string(c.Method()) == "GET" && len(parts) == 6 && parts[1] == "api" && parts[2] == "terminal" && parts[3] == "sessions" && parts[4] != "" && parts[5] == "attach"
		if authed || termWS {
			if termWS {
				c.Request.Header.Set("Origin", "http://"+string(c.Host()))
			}
			c.Next(ctx)
			return
		}
	}
	m := string(c.Method())
	needOrigin := (m != "GET" && m != "HEAD" && m != "OPTIONS") || ws
	if (strings.HasPrefix(string(c.Path()), "/api/") && (len(c.GetHeader("Origin")) > 0 || len(c.GetHeader("Referer")) > 0) || needOrigin) && !sameOriginRequest(c, ws) {
		abortWithLocalizedError(c, 403, "api.access.originRejected")
		return
	}
	if accessInfo.isDirectLocal {
		c.Next(ctx)
		return
	}
	access := g.config()
	if !access.AllowLANAccess {
		abortWithLocalizedError(c, 403, "api.access.lanDisabled")
		return
	}
	p := string(c.Request.Path())
	if (!strings.HasPrefix(p, "/api/") && p != "/api") || p == "/api/auth/status" || p == "/api/auth/login" || p == "/api/auth/pair" || p == "/api/auth/logout" || g.sessions.authorized(string(c.Cookie(g.cookieName)), access) {
		c.Next(ctx)
		return
	}
	c.Response.Header.Set("Cache-Control", "no-store")
	c.Response.Header.Set("X-Denova-Auth", "required")
	abortWithLocalizedError(c, 401, "api.access.authRequired")
}

func sameOriginRequest(c *app.RequestContext, ws bool) bool {
	origin := firstHeader(c, "Origin", "Referer")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host, scheme := string(c.Host()), string(c.Request.URI().Scheme())
	if isLocalClientIP(directClientIP(c)) {
		host, scheme = cmp.Or(string(c.GetHeader("X-Forwarded-Host")), host), cmp.Or(string(c.GetHeader("X-Forwarded-Proto")), scheme)
	}
	if ws && (scheme == "ws" || scheme == "wss") {
		scheme = "http" + scheme[2:]
	}
	return strings.EqualFold(parsed.Host, host) && strings.EqualFold(parsed.Scheme, scheme)
}

func (g *remoteAccessGate) registerRoutes(h *hertzserver.Hertz) {
	h.GET("/api/auth/status", g.status)
	h.POST("/api/auth/login", g.login)
	h.POST("/api/auth/logout", g.logout)
	h.POST("/api/auth/pair", g.pair)
	h.POST("/api/auth/link", localHostEffectMiddleware, g.link)
}

func (g *remoteAccessGate) lanHTTPURL(c *app.RequestContext) string {
	fallback, host, scheme := config.LANHTTPURL(g.port), string(c.GetHeader("X-Forwarded-Host")), cmp.Or(string(c.GetHeader("X-Forwarded-Proto")), "http")
	if !isLocalClientIP(directClientIP(c)) || host == "" || (scheme != "http" && scheme != "https") {
		return fallback
	}
	endpoint, err := url.Parse(scheme + "://" + host)
	if err != nil || endpoint.Host != host || endpoint.Hostname() == "" {
		return fallback
	}
	addr := config.LANAddress()
	if port := endpoint.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fallback
		}
		addr = net.JoinHostPort(addr, port)
	}
	return scheme + "://" + addr
}

func bindAuthJSON[T any](c *app.RequestContext) (T, bool) {
	var in T
	if len(c.Request.Body()) > 4096 || c.BindJSON(&in) != nil {
		abortWithLocalizedError(c, 400, "api.common.invalidBody")
		return in, false
	}
	return in, true
}

func (g *remoteAccessGate) status(_ context.Context, c *app.RequestContext) {
	accessInfo, access := classifyClientAccess(c), g.config()
	local := accessInfo.isDirectLocal
	res := map[string]any{"local": local, "authenticated": local || g.sessions.authorized(string(c.Cookie(g.cookieName)), access)}
	if local && access.AllowLANAccess && g.listeningLAN {
		res["lan_url"] = g.lanHTTPURL(c) + "/"
	}
	c.Response.Header.Set("Cache-Control", "no-store")
	c.JSON(200, res)
}

func (g *remoteAccessGate) login(ctx context.Context, c *app.RequestContext) {
	access := g.config()
	if !access.AllowLANAccess {
		abortWithLocalizedError(c, 403, "api.access.lanDisabled")
		return
	}
	accessInfo := classifyClientAccess(c)
	if ok, retryAfter := g.limiter.allow(accessInfo.clientIP); !ok {
		secs := max(1, int((retryAfter+time.Second-1)/time.Second))
		c.Response.Header.Set("Retry-After", strconv.Itoa(secs))
		slog.WarnContext(ctx, "remote_login_rate_limited", "client_ip", accessInfo.clientIP, "retry_after_seconds", secs)
		abortWithLocalizedError(c, 429, "api.access.tooManyAttempts")
		return
	}
	in, ok := bindAuthJSON[struct{ Username, Password string }](c)
	if !ok {
		return
	}
	release, acquired := g.limiter.acquire()
	if !acquired {
		c.Response.Header.Set("Retry-After", "1")
		slog.WarnContext(ctx, "remote_login_concurrency_limited", "client_ip", accessInfo.clientIP)
		abortWithLocalizedError(c, 429, "api.access.tooManyAttempts")
		return
	}
	valid := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Username)), []byte(access.Username)) == 1 &&
		config.CheckRemoteAccessPassword(access.PasswordHash, in.Password)
	release()
	if !valid {
		g.limiter.recordFailure(accessInfo.clientIP)
		slog.InfoContext(ctx, "remote_login_rejected", "client_ip", accessInfo.clientIP)
		abortWithLocalizedError(c, 401, "api.access.invalidCredentials")
		return
	}
	g.limiter.clear(accessInfo.clientIP)
	g.finishAuth(ctx, c, "remote_login_succeeded", func() (string, error) { return g.sessions.issue(access) })
}

func (g *remoteAccessGate) logout(ctx context.Context, c *app.RequestContext) {
	if err := g.sessions.revoke(string(c.Cookie(g.cookieName))); err != nil {
		g.storeFailure(ctx, c, err)
	} else {
		g.setCookie(c, "", -1)
		c.Status(204)
		slog.InfoContext(ctx, "remote_logout_succeeded", "client_ip", requestClientIP(c))
	}
}

func (g *remoteAccessGate) link(ctx context.Context, c *app.RequestContext) {
	host, err := url.Parse("http://" + string(c.Host()))
	access := g.config()
	if err != nil || (host.Hostname() != "localhost" && !isLocalClientIP(host.Hostname())) {
		abortWithLocalizedError(c, 403, "api.access.localHostEffect")
	} else if !access.AllowLANAccess || !g.listeningLAN {
		abortWithLocalizedError(c, 403, "api.access.lanDisabled")
	} else if token, err := g.sessions.createPairing(access); err != nil {
		g.storeFailure(ctx, c, err)
	} else {
		c.Response.Header.Set("Cache-Control", "no-store")
		c.JSON(200, map[string]any{"url": g.lanHTTPURL(c) + "/#pair=" + token, "expires_in": int(pairingLinkLifetime.Seconds())})
		slog.InfoContext(ctx, "remote_pairing_link_created")
	}
}

func (g *remoteAccessGate) pair(ctx context.Context, c *app.RequestContext) {
	if in, ok := bindAuthJSON[struct{ Token string }](c); ok {
		g.finishAuth(ctx, c, "remote_pairing_succeeded", func() (string, error) { return g.sessions.exchangePairing(in.Token, g.config()) })
	}
}

func (g *remoteAccessGate) finishAuth(ctx context.Context, c *app.RequestContext, event string, issue func() (string, error)) {
	if token, err := issue(); errors.Is(err, errPairingInvalid) {
		abortWithLocalizedError(c, 401, "api.access.pairingInvalid")
	} else if err != nil {
		g.storeFailure(ctx, c, err)
	} else {
		g.setCookie(c, token, int(browserSessionLifetime.Seconds()))
		accessInfo := classifyClientAccess(c)
		slog.InfoContext(ctx, event, "client_ip", accessInfo.clientIP)
		c.JSON(200, map[string]any{"local": accessInfo.isDirectLocal, "authenticated": true})
	}
}

func (g *remoteAccessGate) setCookie(c *app.RequestContext, token string, maxAge int) {
	secure := string(c.Request.URI().Scheme()) == "https" ||
		(isLocalClientIP(directClientIP(c)) && strings.EqualFold(string(c.GetHeader("X-Forwarded-Proto")), "https"))
	c.SetCookie(g.cookieName, token, maxAge, "/", "", protocol.CookieSameSiteLaxMode, secure, true)
	c.Response.Header.Set("Cache-Control", "no-store")
}

func (g *remoteAccessGate) storeFailure(ctx context.Context, c *app.RequestContext, err error) {
	slog.ErrorContext(ctx, "remote_access_store_failed", "error", err)
	abortWithLocalizedError(c, 503, "api.access.storeFailed")
}
