package api

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"denova/config"
)

func TestServerHostAndLocalIPHelpers(t *testing.T) {
	if s := NewServer(newTestApplication(t), "0"); s.host != config.LocalHTTPHost {
		t.Fatalf("default host = %q", s.host)
	}
	if s := NewServer(newLANTestApplication(t), "0"); s.host != config.LANHTTPHost {
		t.Fatalf("LAN host = %q", s.host)
	}
	for ip, want := range map[string]bool{"127.0.0.1": true, "::1": true, "192.168.1.8": false, "10.0.0.2": false, "": false} {
		if isLocalClientIP(ip) != want {
			t.Fatalf("isLocalClientIP(%q) = %v, want %v", ip, !want, want)
		}
	}
	if got, ok := forwardedClientIP("127.0.0.1, 203.0.113.42"); !ok || got != "203.0.113.42" {
		t.Fatalf("spoofed forwardedClientIP = %q, %v", got, ok)
	}
	if got, ok := forwardedClientIP(" 192.168.1.8, 127.0.0.1"); !ok || got != "192.168.1.8" {
		t.Fatalf("chained forwardedClientIP = %q, %v", got, ok)
	}
	if got, ok := forwardedClientIP("127.0.0.1, ::1"); !ok || got != "::1" {
		t.Fatalf("local forwardedClientIP = %q, %v", got, ok)
	}
	for _, bad := range []string{"unknown, ", "127.0.0.1, unknown", ","} {
		if got, ok := forwardedClientIP(bad); ok || got != "" {
			t.Fatalf("invalid forwarded header %q = %q, %v", bad, got, ok)
		}
	}
	called := false
	h := hertzserver.Default()
	h.POST("/native", localHostEffectMiddleware, func(_ context.Context, c *app.RequestContext) { called = true; c.Status(204) })
	mustStatus(t, ut.PerformRequest(h.Engine, "POST", "/native", nil,
		ut.Header{Key: "X-Forwarded-For", Value: "192.168.1.8"}, ut.Header{Key: "X-Denova-Locale", Value: "en-US"}), 403)
	if called {
		t.Fatal("localHostEffectMiddleware called next for remote client")
	}
}

func TestPlatformManagementHostOnlyAndLANAccess(t *testing.T) {
	for _, tc := range []struct {
		path, method string
		hostOnly     bool
	}{
		{"/api/platform/manage/runtimes", "GET", false}, {"/api/platform/manage/catalog", "GET", false},
		{"/api/platform/manage/packages/plugin", "GET", false}, {"/api/platform/manage/packages/plugin/example/impact", "GET", false},
		{"/api/platform/manage/development", "GET", false}, {"/api/platform/manage/projects/p1/extensions", "GET", false},
		{"/api/platform/manage/instances/one/export", "GET", true}, {"/api/platform/manage/instances/one/export", "HEAD", true},
		{"/api/platform/manage/development/dev1/check", "GET", true}, {"/api/platform/manage/development/dev1/check", "HEAD", true},
		{"/api/platform/manage/development/dev1/build", "GET", false}, {"/api/platform/manage/development/dev1/build", "HEAD", false},
		{"/api/platform/manage/packages/plugin/example/update", "GET", true}, {"/api/platform/manage/packages/plugin/example/update", "HEAD", true},
		{"/api/platform/manage/packages/game/example/update", "GET", true}, {"/api/platform/manage/instances/one", "PATCH", false},
		{"/api/platform/manage/instances/one", "DELETE", false}, {"/api/platform/manage/runtimes/one/consumers/two", "DELETE", false},
		{"/api/platform/manage/projects/p1/plugins/example/content", "POST", false}, {"/api/platform/manage", "POST", true},
		{"/api/platform/manage/new-action", "POST", true}, {"/api/platform/manage/runtimes/plugin/extra", "POST", true},
		{"/api/platform/manage/projects/p1/extensions/extra", "PUT", true}, {"/api/platform/manage/instances/one/stop", "POST", false},
		{"/api/platform/manage/runtimes/one/stop", "POST", false}, {"/api/platform/manage/game-preferences", "PATCH", false},
		{"/api/platform/manage/projects/p1/extensions", "PUT", false}, {"/api/platform/manage/instances", "POST", true},
		{"/api/platform/manage/instances/one/open", "POST", true}, {"/api/platform/manage/instances/one/upgrade", "POST", true},
		{"/api/platform/manage/plugin-actions/open", "POST", true}, {"/api/platform/manage/runtimes/plugin", "POST", true},
		{"/api/platform/manage/packages/install", "POST", true}, {"/api/platform/manage/packages/preview", "POST", true},
		{"/api/platform/manage/packages/plugin/example", "PATCH", true}, {"/api/platform/manage/development/link", "POST", true},
		{"/api/platform/manage/candidates/one", "DELETE", true},
	} {
		if got := platformManagementHostOnly(tc.path, tc.method); got != tc.hostOnly {
			t.Fatalf("%s %s host-only = %v, want %v", tc.method, tc.path, got, tc.hostOnly)
		}
	}

	server := NewServer(newLANTestApplication(t), "7789")
	login := mustStatus(t, performJSONRequest(t, server, "POST", "/api/auth/login", map[string]string{"username": "reader", "password": "secret"}), 200)
	cookie := strings.Split(login.Header().Get("Set-Cookie"), ";")[0]
	if cookie == "" {
		t.Fatal("login returned no session cookie")
	}
	mustStatus(t, ut.PerformRequest(server.engine.Engine, "GET", "/api/platform/manage/runtimes", nil, ut.Header{Key: "X-Forwarded-For", Value: "192.168.1.8"}), 401)
	remote := []ut.Header{{Key: "X-Forwarded-For", Value: "192.168.1.8"}, {Key: "Cookie", Value: cookie}}
	mustStatus(t, ut.PerformRequest(server.engine.Engine, "GET", "/api/platform/manage/runtimes", nil, remote...), 200)
	if r := mustStatus(t, performJSONRequest(t, server, "POST", "/api/platform/manage/instances/one/open", map[string]any{}, remote...), 403); !strings.Contains(r.Body.String(), "LOCAL_HOST_ONLY") {
		t.Fatalf("missing LOCAL_HOST_ONLY: %s", r.Body.String())
	}
	if r := performJSONRequest(t, server, "POST", "/api/platform/manage/instances/one/open", map[string]any{}); r.Code == 403 {
		t.Fatalf("local host action rejected: %s", r.Body.String())
	}
	for _, se := range [][2]string{
		{"GET", "/api/platform/manage/instances/one/export"}, {"GET", "/api/platform/manage/development/dev1/check"},
		{"GET", "/api/platform/manage/packages/plugin/example/update"}, {"HEAD", "/api/platform/manage/instances/one/export"},
	} {
		if r := mustStatus(t, ut.PerformRequest(server.engine.Engine, se[0], se[1], nil, remote...), 403); !strings.Contains(r.Body.String(), "LOCAL_HOST_ONLY") {
			t.Fatalf("remote side-effect read %v: %s", se, r.Body.String())
		}
	}
	if r := performJSONRequest(t, server, "PATCH", "/api/platform/manage/instances/one", map[string]string{"title": "moved"}, remote...); r.Code == 403 {
		t.Fatalf("remote authorized write rejected: %s", r.Body.String())
	}
}

func TestRemoteAccessBootstrapCookiePairingAndOrigins(t *testing.T) {
	gate, h, access := testRemoteAccess(t)
	for _, p := range []string{"/", "/assets/app.js", "/api/auth/status"} {
		mustStatus(t, remoteRequest(h, "GET", p, "", ""), 200)
	}
	for _, p := range []string{"/api/private", "/api/terminal/sessions/one/attach"} {
		if res := mustStatus(t, remoteRequest(h, "GET", p, "", ""), 401); res.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("unexpected WWW-Authenticate on %s", p)
		}
	}
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", `{"username":"reader","password":"wrong"}`, ""), 401)
	login := remoteRequest(h, "POST", "/api/auth/login", `{"username":"reader","password":"secret"}`, "")
	if st := mustDecode[struct {
		Authenticated bool `json:"authenticated"`
	}](t, login, 200); !st.Authenticated {
		t.Fatalf("login status: %s", login.Body.String())
	}
	cookies := (&http.Response{Header: http.Header{"Set-Cookie": []string{login.Header().Get("Set-Cookie")}}}).Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].MaxAge != int(browserSessionLifetime.Seconds()) {
		t.Fatalf("HTTP cookie attributes: %v", login.Header())
	}
	cookie := cookies[0].Name + "=" + cookies[0].Value
	for _, p := range []string{"/", "/api/private", "/api/terminal/sessions/one/attach"} {
		mustStatus(t, remoteRequest(h, "GET", p, "", cookie), 200)
	}
	if !newBrowserSessions(access.DataDir).authorized(cookies[0].Value, *access) {
		t.Fatal("login did not survive restart")
	}
	if stored, err := os.ReadFile(filepath.Join(access.DataDir, "remote-access-sessions.json")); err != nil || strings.Contains(string(stored), cookies[0].Value) || strings.Contains(string(stored), `"secret"`) {
		t.Fatal("raw credential persisted or store missing")
	}
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/logout", "", cookie), 204)
	if gate.sessions.authorized(cookies[0].Value, *access) || newBrowserSessions(access.DataDir).authorized(cookies[0].Value, *access) {
		t.Fatal("revoked token remained valid")
	}

	mustStatus(t, remoteRequest(h, "POST", "/api/auth/link", "", ""), 401)
	token := must(gate.sessions.issue(*access))(t)
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/link", "", gate.cookieName+"="+token), 403)
	linkRes := mustDecode[struct {
		URL string `json:"url"`
	}](t, ut.PerformRequest(h.Engine, "POST", "http://localhost:7789/api/auth/link", nil), 200)
	if !strings.Contains(linkRes.URL, "/#pair=") {
		t.Fatalf("invalid link URL: %s", linkRes.URL)
	}
	pairBody := `{"token":"` + strings.Split(linkRes.URL, "#pair=")[1] + `"}`
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/pair", pairBody, ""), 200)
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/pair", pairBody, ""), 401)
	first, _ := gate.sessions.createPairing(*access)
	second, _ := gate.sessions.createPairing(*access)
	if _, err := gate.sessions.exchangePairing(first, *access); err == nil {
		t.Fatal("superseded link worked")
	}
	gate.sessions.pairing.ExpiresAt = time.Now().Add(-time.Second)
	if _, err := gate.sessions.exchangePairing(second, *access); err == nil {
		t.Fatal("expired link worked")
	}
	for _, p := range []string{"/api/auth/login", "/api/auth/pair", "/api/auth/logout", "/api/private"} {
		mustStatus(t, remoteRequest(h, "POST", p, "{}", "", ut.Header{Key: "Origin", Value: "http://attacker.test"}, ut.Header{Key: "Host", Value: "192.168.1.9:7789"}), 403)
	}
	mustStatus(t, remoteRequest(h, "GET", "/api/terminal/sessions/one/attach", "", "", ut.Header{Key: "Origin", Value: "http://attacker.test"}, ut.Header{Key: "Upgrade", Value: "websocket"}), 403)
	httpsLogin := mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", `{"username":"reader","password":"secret"}`, "",
		ut.Header{Key: "Origin", Value: "https://denova.test"}, ut.Header{Key: "X-Forwarded-Host", Value: "denova.test"}, ut.Header{Key: "X-Forwarded-Proto", Value: "https"}), 200)
	if !strings.Contains(strings.ToLower(httpsLogin.Header().Get("Set-Cookie")), "secure") {
		t.Fatalf("HTTPS proxy login missing Secure cookie: %v", httpsLogin.Header())
	}
	access.PasswordHash = "changed"
	if gate.sessions.authorized(token, *access) || newBrowserSessions(access.DataDir).authorized(token, *access) {
		t.Fatal("password change did not revoke old token")
	}
	access.AllowLANAccess = false
	mustStatus(t, remoteRequest(h, "GET", "/", "", ""), 403)

	corruptRoot := t.TempDir()
	corruptPath := filepath.Join(corruptRoot, "remote-access-sessions.json")
	_ = os.WriteFile(corruptPath, []byte("broken"), 0o600)
	if _, err := newBrowserSessions(corruptRoot).issue(config.RemoteAccessConfig{}); err == nil {
		t.Fatal("corrupt store silently overwritten")
	}
	if data, _ := os.ReadFile(corruptPath); string(data) != "broken" {
		t.Fatal("corrupt store was overwritten")
	}
}

func TestRemoteAccessAdvertisesBrowserEndpoint(t *testing.T) {
	_, h, _ := testRemoteAccess(t)
	for _, tc := range []struct {
		name    string
		headers []ut.Header
		origin  string
	}{
		{"packaged backend", nil, config.LANHTTPURL(7789)},
		{"Vite frontend", []ut.Header{{Key: "X-Forwarded-Host", Value: "localhost:7788"}, {Key: "X-Forwarded-Proto", Value: "http"}}, config.LANHTTPURL(7788)},
		{"custom frontend port", []ut.Header{{Key: "X-Forwarded-Host", Value: "[::1]:15173"}, {Key: "X-Forwarded-Proto", Value: "http"}}, config.LANHTTPURL(15173)},
		{"HTTPS proxy", []ut.Header{{Key: "X-Forwarded-Host", Value: "localhost"}, {Key: "X-Forwarded-Proto", Value: "https"}}, "https://" + config.LANAddress()},
		{"invalid forwarded port", []ut.Header{{Key: "X-Forwarded-Host", Value: "localhost:99999"}}, config.LANHTTPURL(7789)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := mustDecode[struct {
				Local         bool   `json:"local"`
				Authenticated bool   `json:"authenticated"`
				LANURL        string `json:"lan_url"`
			}](t, ut.PerformRequest(h.Engine, "GET", "http://localhost:7789/api/auth/status", nil, tc.headers...), 200)
			if !res.Local || !res.Authenticated || res.LANURL != tc.origin+"/" {
				t.Fatalf("status = %+v, want LAN URL %s/", res, tc.origin)
			}
			pairing := mustDecode[struct {
				URL string `json:"url"`
			}](t, ut.PerformRequest(h.Engine, "POST", "http://localhost:7789/api/auth/link", nil, tc.headers...), 200)
			parsed := must(url.Parse(pairing.URL))(t)
			if frag, _ := url.ParseQuery(parsed.Fragment); frag.Get("pair") == "" {
				t.Fatalf("missing pairing token: %s", pairing.URL)
			}
			parsed.Fragment = ""
			if parsed.String() != res.LANURL {
				t.Fatalf("pairing endpoint = %s, want %s", parsed, res.LANURL)
			}
		})
	}
}

func TestDesktopAndPlatformOriginIsolation(t *testing.T) {
	for _, origin := range []string{"mygo://localhost", "http://mygo.localhost"} {
		t.Run("desktop/"+origin, func(t *testing.T) {
			gate, h, _ := testRemoteAccess(t)
			gate.desktopToken, gate.desktopOrigin = "private-host-token", origin
			h.GET("/api/terminal/sessions/protected/attach", func(_ context.Context, c *app.RequestContext) {
				if string(c.GetHeader("Origin")) != "http://localhost" {
					t.Errorf("socket origin not normalized: %s", c.GetHeader("Origin"))
				}
				if c.Query("token") != "session-token" {
					c.Status(403)
				} else {
					c.Status(200)
				}
			})
			for _, tc := range []struct {
				path, orig, cred, upg string
				want                  int
			}{
				{"/api/private", origin, "private-host-token", "", 200}, {"/api/private", origin, "", "", 403},
				{"/api/private", "http://127.0.0.1:3456", "private-host-token", "", 403}, {"/api/private", "mygo://attacker", "private-host-token", "", 403},
				{"/api/terminal/sessions/protected/attach?token=session-token", origin, "", "websocket", 200},
				{"/api/terminal/sessions/protected/attach", origin, "", "websocket", 403},
				{"/api/terminal/sessions/protected/attach?token=session-token", "http://127.0.0.1:3456", "", "websocket", 403},
				{"/api/terminal/sessions/protected/attach?token=session-token", origin, "", "", 403},
				{"/api/private", origin, "", "websocket", 403},
			} {
				mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://localhost"+tc.path, nil,
					ut.Header{Key: "Host", Value: "localhost"}, ut.Header{Key: "Origin", Value: tc.orig},
					ut.Header{Key: "X-Denova-Desktop", Value: tc.cred}, ut.Header{Key: "Upgrade", Value: tc.upg}), tc.want)
			}
		})
	}
	_, h, _ := testRemoteAccess(t)
	for _, hdr := range []ut.Header{{Key: "Origin", Value: "http://127.0.0.1:49000"}, {Key: "Referer", Value: "http://127.0.0.1:49000/views/stage/"}} {
		mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://localhost:7789/api/private", nil, hdr), 403)
	}
	mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://localhost:7789/api/private", nil, ut.Header{Key: "Origin", Value: "http://localhost:7789"}), 200)
	for _, tc := range []struct {
		origin, proto string
		status        int
	}{
		{"http://127.0.0.1:15173", "ws", 200}, {"https://127.0.0.1:15173", "wss", 200}, {"http://127.0.0.1:49000", "ws", 403},
	} {
		mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://localhost:7789/api/terminal/sessions/one/attach", nil,
			ut.Header{Key: "Origin", Value: tc.origin}, ut.Header{Key: "Upgrade", Value: "websocket"},
			ut.Header{Key: "X-Forwarded-Host", Value: "127.0.0.1:15173"}, ut.Header{Key: "X-Forwarded-Proto", Value: tc.proto}), tc.status)
	}
}

func TestReverseProxySpoofingCannotBypassAuthOrLocalGates(t *testing.T) {
	gate, h, access := testRemoteAccess(t)
	gate.desktopToken, gate.desktopOrigin = "private-host-token", "mygo://localhost"
	h.POST("/api/local-only", localHostEffectMiddleware, func(_ context.Context, c *app.RequestContext) { c.Status(204) })

	for _, tc := range []struct {
		name    string
		url     string
		headers []ut.Header
	}{
		{"spoofed leftmost loopback XFF", "http://localhost:7789/api/private", []ut.Header{{Key: "X-Forwarded-For", Value: "127.0.0.1, 203.0.113.42"}}},
		{"malformed XFF fails closed", "http://localhost:7789/api/private", []ut.Header{{Key: "X-Forwarded-For", Value: "127.0.0.1, unknown"}}},
		{"X-Real-IP remote", "http://localhost:7789/api/private", []ut.Header{{Key: "X-Real-IP", Value: "203.0.113.42"}}},
		{"CF-Connecting-IP remote", "http://localhost:7789/api/private", []ut.Header{{Key: "CF-Connecting-IP", Value: "203.0.113.42"}}},
		{"RFC Forwarded remote", "http://localhost:7789/api/private", []ut.Header{{Key: "Forwarded", Value: `for=127.0.0.1, for="203.0.113.42:54321";proto=https`}}},
		{"RFC Forwarded obfuscated fails closed", "http://localhost:7789/api/private", []ut.Header{{Key: "Forwarded", Value: "for=_hidden;proto=https"}}},
		{"non-local Host without XFF", "http://denova.example.com/api/private", nil},
		{"non-local Host with spoofed local X-Forwarded-Host", "http://denova.example.com/api/private", []ut.Header{{Key: "X-Forwarded-Host", Value: "localhost"}}},
		{"non-local X-Forwarded-Host", "http://127.0.0.1:7789/api/private", []ut.Header{{Key: "X-Forwarded-Host", Value: "denova.example.com"}}},
		{"bare HTTPS proxy without X-Forwarded-Host", "http://127.0.0.1:7789/api/private", []ut.Header{{Key: "X-Forwarded-Proto", Value: "https"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			access.AllowLANAccess = true
			mustStatus(t, ut.PerformRequest(h.Engine, "GET", tc.url, nil, tc.headers...), 401)

			// Even with AllowLANAccess disabled, spoofed/proxied requests must never be treated as local.
			access.AllowLANAccess = false
			mustStatus(t, ut.PerformRequest(h.Engine, "GET", tc.url, nil, tc.headers...), 403)
			access.AllowLANAccess = true

			// Local-host side-effect routes must stay blocked even with a valid remote session cookie.
			token := must(gate.sessions.issue(*access))(t)
			localURL := strings.Replace(tc.url, "/api/private", "/api/local-only", 1)
			localHeaders := append(append([]ut.Header(nil), tc.headers...), ut.Header{Key: "Cookie", Value: gate.cookieName + "=" + token})
			mustStatus(t, ut.PerformRequest(h.Engine, "POST", localURL, nil, localHeaders...), 403)
		})
	}

	// Proxied requests cannot abuse the Desktop WebView terminal WebSocket exemption.
	mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://localhost:7789/api/terminal/sessions/one/attach", nil,
		ut.Header{Key: "Origin", Value: "mygo://localhost"}, ut.Header{Key: "Upgrade", Value: "websocket"},
		ut.Header{Key: "X-Forwarded-For", Value: "127.0.0.1, 203.0.113.42"}), 403)

	// Local Vite dev proxy (loopback XFF + local Host + local X-Forwarded-Host + http) stays direct local.
	mustStatus(t, ut.PerformRequest(h.Engine, "GET", "http://127.0.0.1:7789/api/private", nil,
		ut.Header{Key: "X-Forwarded-For", Value: "127.0.0.1"},
		ut.Header{Key: "X-Forwarded-Host", Value: "localhost:7788"},
		ut.Header{Key: "X-Forwarded-Proto", Value: "http"}), 200)
}

func TestRemoteLoginRateLimitAndConcurrencyGuard(t *testing.T) {
	gate, h, _ := testRemoteAccess(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	gate.limiter.now = func() time.Time { return now }

	badBody := `{"username":"reader","password":"wrong"}`
	goodBody := `{"username":"reader","password":"secret"}`
	for i := 0; i < loginRateLimitMaxFails; i++ {
		mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", badBody, ""), 401)
	}
	limited := mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", goodBody, ""), 429)
	if limited.Header().Get("Retry-After") == "" {
		t.Fatalf("missing Retry-After header on 429: %v", limited.Header())
	}
	assertContains(t, limited.Body.String(), "api.access.tooManyAttempts")

	// Independent client IP is unaffected by another client's rate limit.
	otherIP := ut.PerformRequest(h.Engine, "POST", "/api/auth/login",
		&ut.Body{Body: strings.NewReader(goodBody), Len: len(goodBody)},
		ut.Header{Key: "X-Forwarded-For", Value: "192.168.1.99"},
		ut.Header{Key: "Content-Type", Value: "application/json"})
	mustStatus(t, otherIP, 200)

	// Advancing past the rate-limit window restores login and clears history on success.
	now = now.Add(loginRateLimitWindow + time.Second)
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", goodBody, ""), 200)

	// Concurrency guard rejects bursts beyond loginMaxConcurrentAuth without blocking.
	for i := 0; i < cap(gate.limiter.sem); i++ {
		gate.limiter.sem <- struct{}{}
	}
	defer func() {
		for len(gate.limiter.sem) > 0 {
			<-gate.limiter.sem
		}
	}()
	mustStatus(t, remoteRequest(h, "POST", "/api/auth/login", goodBody, ""), 429)
}

func TestResolveWebRoot(t *testing.T) {
	for _, tc := range []struct {
		name, override, want string
		files                []string
	}{
		{"compiled frontend over source", "", "web/dist", []string{"web/index.html", "web/src/main.tsx", "web/dist/index.html"}},
		{"packaged frontend", "", "web", []string{"web/index.html", "web/assets/app.js"}},
		{"explicit override", "custom", "custom", []string{"custom/index.html", "web/dist/index.html"}},
		{"explicit source dir resolves dist", "custom", "custom/dist", []string{"custom/index.html", "custom/src/main.tsx", "custom/dist/index.html"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("DENOVA_WEB_DIR", tc.override)
			t.Setenv("NOVA_WEB_DIR", "")
			for _, name := range tc.files {
				_ = os.MkdirAll(filepath.Dir(name), 0o755)
				mustNoErr(t, os.WriteFile(name, []byte("fixture"), 0o644))
			}
			if got, want := resolveWebRoot(), normalizeStaticRoot(tc.want); got != want {
				t.Fatalf("static root = %q, want %q", got, want)
			}
		})
	}
	t.Run("never serves unbuilt source", func(t *testing.T) {
		t.Chdir(t.TempDir())
		t.Setenv("DENOVA_WEB_DIR", "")
		t.Setenv("NOVA_WEB_DIR", "")
		_ = os.MkdirAll("web/src", 0o755)
		for _, name := range []string{"web/index.html", "web/src/main.tsx"} {
			_ = os.WriteFile(name, []byte("unbuilt"), 0o644)
		}
		if got := resolveWebRoot(); got == normalizeStaticRoot("web") {
			t.Fatalf("unbuilt source selected: %s", got)
		}
	})
}
