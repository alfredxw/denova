package desktop

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"denova/internal/update"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

//go:embed preload.js
var preload string

// Bridge exposes shell-only IPC operations to the owning page.
type Bridge struct{ shell *shell }

type DirectorySelection struct {
	Path     string `json:"path"`
	Canceled bool   `json:"canceled"`
}

type Appearance struct {
	Locale string `json:"locale"`
	Theme  string `json:"theme"`
}

type UpdatePreferences struct {
	AutomaticChecks    bool `json:"automaticChecks"`
	AutomaticDownloads bool `json:"automaticDownloads"`
}

func desktopOrigin() string {
	if runtime.GOOS == "windows" {
		return "http://mygo.localhost"
	}
	return "mygo://localhost"
}

func ownPage(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && (u.Scheme+"://"+u.Host == desktopOrigin() || u.Scheme+"://"+u.Host == "mygo://localhost")
}

func sanitizeProxyHeaders(h http.Header, token string) {
	for _, key := range []string{"Cookie", "Referer", "Authorization", "X-Denova-Desktop"} {
		h.Del(key)
	}
	h.Set("Origin", desktopOrigin())
	if token != "" {
		h.Set("X-Denova-Desktop", token)
	}
}

func (s *shell) serve(w http.ResponseWriter, r *http.Request) {
	page := mygo.CallerPage(r.Context())
	if page == nil || page.Window() != s.window.Load() || !ownPage(r.URL.String()) {
		http.Error(w, "Untrusted desktop request", http.StatusForbidden)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != desktopOrigin() {
		http.Error(w, "Untrusted origin", http.StatusForbidden)
		return
	}
	b := s.backend.Load()
	if b == nil || b.stopping.Load() {
		http.Error(w, "Backend unavailable", http.StatusServiceUnavailable)
		return
	}
	upstream := b.url
	if renderer := os.Getenv("DENOVA_DESKTOP_RENDERER_URL"); renderer != "" && r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") {
		upstream = renderer
	}
	target, err := url.Parse(upstream)
	if err != nil {
		http.Error(w, "Invalid backend URL", http.StatusBadGateway)
		return
	}
	token := ""
	if upstream == b.url {
		token = b.token
	}
	proxy := httputil.ReverseProxy{
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			sanitizeProxyHeaders(p.Out.Header, token)
		},
		ModifyResponse: func(response *http.Response) error { response.Header.Del("Set-Cookie"); return nil },
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				slog.Error("Desktop proxy failed", "path", r.URL.Path, "error", err)
			}
			http.Error(w, "Backend unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

func (s *shell) preloadScript(b *backend) string {
	platform := runtime.GOOS
	if platform == "windows" {
		platform = "win32"
	}
	info, _ := json.Marshal(map[string]string{"platform": platform, "backendOrigin": b.url})
	return "const denovaShell=" + string(info) + ";\n" + preload
}

func (s *shell) allowFetch(r *http.Request) bool {
	p := mygo.CallerPage(r.Context())
	return p != nil && p.Window() == s.window.Load() && ownPage(p.URL()) && r.URL.Scheme == "http" && r.URL.Host == "mygo.localhost" && r.URL.User == nil && strings.HasPrefix(r.URL.Path, "/api/")
}

func (s *shell) RoundTrip(r *http.Request) (*http.Response, error) {
	if !s.allowFetch(r) {
		return nil, errors.New("untrusted desktop API request")
	}
	b := s.backend.Load()
	if b == nil || b.stopping.Load() {
		return nil, errors.New("backend unavailable")
	}
	target, err := url.Parse(b.url)
	if err != nil {
		return nil, err
	}
	req := r.Clone(r.Context())
	req.URL.Scheme, req.URL.Host, req.Host = target.Scheme, target.Host, target.Host
	sanitizeProxyHeaders(req.Header, b.token)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Header.Del("Set-Cookie")
	return resp, nil
}

func (b *Bridge) authorize(ctx context.Context) error {
	p := mygo.CallerPage(ctx)
	if p == nil || p.Window() != b.shell.window.Load() || !ownPage(p.URL()) {
		return errors.New("untrusted desktop caller")
	}
	return nil
}

func (b *Bridge) ChooseDirectory(ctx context.Context, initial string) (DirectorySelection, error) {
	if err := b.authorize(ctx); err != nil {
		return DirectorySelection{}, err
	}
	return b.shell.chooseDirectory(initial)
}

func (b *Bridge) ChangeDataDirectory(ctx context.Context) error {
	if err := b.authorize(ctx); err != nil {
		return err
	}
	return b.shell.changeData(ctx)
}

func (b *Bridge) SetAppearance(ctx context.Context, appearance Appearance) error {
	if err := b.authorize(ctx); err != nil {
		return err
	}
	if (appearance.Locale != "en-US" && appearance.Locale != "zh-CN") || (appearance.Theme != "dark" && appearance.Theme != "light" && appearance.Theme != "system") {
		return errors.New("invalid appearance")
	}
	b.shell.preferencesMu.Lock()
	changed := b.shell.preferences.Locale != appearance.Locale || b.shell.preferences.Theme != appearance.Theme
	b.shell.preferences.Locale, b.shell.preferences.Theme = appearance.Locale, appearance.Theme
	err := b.shell.savePreferencesLocked()
	b.shell.preferencesMu.Unlock()
	if changed {
		mygo.RunOnMain(func() {
			mygo.Theme.SetSource(mygo.ThemeSource(appearance.Theme))
			mygo.App.SetLocale(appearance.Locale)
			b.shell.menus()
		})
	}
	return err
}

func (b *Bridge) OpenMenu(ctx context.Context, id string, x, y int) error {
	if err := b.authorize(ctx); err != nil {
		return err
	}
	if id != "application" && id != "edit" && id != "view" {
		return errors.New("unknown desktop menu")
	}
	mygo.RunOnMain(func() {
		if menu := mygo.App.Menu(); menu != nil {
			if item := menu.ItemByID(id); item != nil {
				slog.Info("Desktop menu opened", "menu", id)
				w := b.shell.window.Load()
				zoom := w.Page().ZoomFactor()
				mygo.NewMenu(item.Submenu).PopupAt(w, int(float64(x)*zoom), int(float64(y)*zoom))
			}
		}
	})
	return nil
}

func (b *Bridge) OpenUpdates(ctx context.Context) error {
	if err := b.authorize(ctx); err != nil {
		return err
	}
	updater.CheckForUpdates()
	return nil
}

func (b *Bridge) UpdatePreferences(ctx context.Context) (UpdatePreferences, error) {
	if err := b.authorize(ctx); err != nil {
		return UpdatePreferences{}, err
	}
	return UpdatePreferences{updater.AutomaticChecks(), updater.AutomaticDownloads()}, nil
}

func (b *Bridge) SetUpdatePreferences(ctx context.Context, p UpdatePreferences) error {
	if err := b.authorize(ctx); err != nil {
		return err
	}
	updater.SetAutomaticDownloads(p.AutomaticDownloads)
	updater.SetAutomaticChecks(p.AutomaticChecks)
	return nil
}

func (b *Bridge) UpdateStatus(ctx context.Context) (update.Status, error) {
	if err := b.authorize(ctx); err != nil {
		return update.Status{}, err
	}
	b.shell.preferencesMu.Lock()
	completed := b.shell.preferences.CompletedUpdate
	b.shell.preferencesMu.Unlock()
	status := update.Status{Distribution: "desktop", Phase: "idle", CurrentVersion: mygo.App.Version(), CheckedAt: updater.LastCheck(), CompletedUpdate: completed}
	if version := updater.AvailableVersion(); version != "" {
		status.Check = &update.CheckResult{CurrentVersion: status.CurrentVersion, LatestVersion: version, UpdateAvailable: true, ReleaseURL: "https://github.com/alfredxw/denova/releases/tag/v" + version, PublishedAt: time.Time{}}
	}
	return status, nil
}
