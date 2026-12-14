package desktop

import (
	"bufio"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"denova/internal/hostruntime"
	"denova/internal/update"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

//go:embed preload.js
var preload string

// backend owns the private control pipe; closing it asks the child to drain and flush journals.
type backend struct {
	url, token, locale string
	cmd                *exec.Cmd
	in                 io.WriteCloser
	replies            chan backendReply
	done               chan struct{}
	requests           sync.Mutex
	stopping           atomic.Bool
	err                error
	nextID             int
}

type backendReply struct {
	Type   string          `json:"type"`
	ID     int             `json:"id"`
	URL    string          `json:"url"`
	Locale string          `json:"locale"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

type activity struct {
	Active    bool                           `json:"active_tasks"`
	Scheduled bool                           `json:"scheduled_tasks"`
	Policy    struct{ Check, Download bool } `json:"policy"`
}

func startBackend(resources, userData, dataDir, origin string, development bool) (*backend, error) {
	name := "denova"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		panic(err)
	}
	var args []string
	if development {
		args = []string{"--dev-mode"}
	}
	b := &backend{token: hex.EncodeToString(token), replies: make(chan backendReply, 8), done: make(chan struct{})}
	b.cmd = exec.Command(filepath.Join(resources, "backend", name), args...)
	b.cmd.Dir, b.cmd.Env, b.cmd.Stderr = userData, append(backendEnvironment(), "DENOVA_DIR="+dataDir), backendLog{}
	hideChildWindow(b.cmd)
	var err error
	if b.in, err = b.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := b.cmd.StdoutPipe()
	if err != nil {
		_ = b.in.Close()
		return nil, err
	}
	if err = b.cmd.Start(); err != nil {
		_ = b.in.Close()
		return nil, err
	}
	go func() {
		defer close(b.done)
		defer close(b.replies)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("Desktop control reader panicked", "error", p)
				_ = b.in.Close()
				b.err = fmt.Errorf("control reader panic: %v", p)
			}
			if err := b.cmd.Wait(); err != nil {
				b.err = err
			}
		}()
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			var reply backendReply
			if err := json.Unmarshal(scanner.Bytes(), &reply); err != nil {
				slog.Error("Invalid desktop backend reply", "error", err)
				continue
			}
			b.replies <- reply
		}
		if err := scanner.Err(); err != nil {
			b.err = err
		}
	}()
	if err := json.NewEncoder(b.in).Encode(map[string]any{"type": "start", "token": b.token, "origin": origin}); err != nil {
		b.stop()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	select {
	case reply, ok := <-b.replies:
		if !ok || reply.Type != "ready" {
			b.stop()
			return nil, errors.New("backend exited before readiness")
		}
		b.url, b.locale = reply.URL, reply.Locale
	case <-ctx.Done():
		b.stop()
		return nil, ctx.Err()
	}
	return b, nil
}

func (b *backend) request(ctx context.Context, kind string, result any) error {
	b.requests.Lock()
	defer b.requests.Unlock()
	if b.stopping.Load() {
		return errors.New("backend is stopping")
	}
	b.nextID++
	if err := json.NewEncoder(b.in).Encode(map[string]any{"id": b.nextID, "type": kind}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		select {
		case reply, ok := <-b.replies:
			if !ok {
				return errors.New("backend exited")
			}
			if reply.ID != b.nextID {
				continue
			}
			if reply.Error != "" {
				return errors.New(reply.Error)
			}
			return json.Unmarshal(reply.Result, result)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (b *backend) stop() {
	if b == nil {
		return
	}
	if !b.stopping.Swap(true) {
		_ = b.in.Close()
	}
	<-b.done
}

type backendLog struct{}

func (backendLog) Write(data []byte) (int, error) {
	slog.Info("Desktop backend", "message", strings.TrimSpace(string(data)))
	return len(data), nil
}

// backendEnvironment supplies the login PATH on macOS GUI launches while preserving explicit PATH overrides.
func backendEnvironment() []string {
	env := os.Environ()
	if runtime.GOOS != "darwin" || os.Getenv("PATH") != "/usr/bin:/bin:/usr/sbin:/sbin" {
		return env
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, err := hostruntime.ResolveEnvironment(ctx, hostruntime.EnvironmentOptions{})
	if err != nil {
		slog.Warn("Login PATH unavailable; using inherited desktop PATH", "error", err)
		return env
	}
	idx := slices.IndexFunc(snapshot.Environment, func(e string) bool { return strings.HasPrefix(e, "PATH=") })
	if idx < 0 {
		return env
	}
	pathEntry := snapshot.Environment[idx]
	if i := slices.IndexFunc(env, func(e string) bool { return strings.HasPrefix(e, "PATH=") }); i >= 0 {
		env[i] = pathEntry
		return env
	}
	return append(env, pathEntry)
}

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

func (s *shell) activeBackend() (*backend, error) {
	if b := s.backend.Load(); b != nil && !b.stopping.Load() {
		return b, nil
	}
	return nil, errors.New("backend unavailable")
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
	b, err := s.activeBackend()
	if err != nil {
		http.Error(w, "Backend unavailable", http.StatusServiceUnavailable)
		return
	}
	upstream, token := b.url, b.token
	if renderer := os.Getenv("DENOVA_DESKTOP_RENDERER_URL"); renderer != "" && r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/") {
		upstream, token = renderer, ""
	}
	target, err := url.Parse(upstream)
	if err != nil {
		http.Error(w, "Invalid backend URL", http.StatusBadGateway)
		return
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
	b, err := s.activeBackend()
	if err != nil {
		return nil, err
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
	var changed bool
	err := b.shell.updatePrefs(func(p *preferences) bool {
		changed = p.Locale != appearance.Locale || p.Theme != appearance.Theme
		p.Locale, p.Theme = appearance.Locale, appearance.Theme
		return true
	})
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
	status := update.Status{Distribution: "desktop", Phase: "idle", CurrentVersion: mygo.App.Version(), CheckedAt: updater.LastCheck(), CompletedUpdate: b.shell.prefs().CompletedUpdate}
	if version := updater.AvailableVersion(); version != "" {
		status.Check = &update.CheckResult{CurrentVersion: status.CurrentVersion, LatestVersion: version, UpdateAvailable: true, ReleaseURL: "https://github.com/alfredxw/denova/releases/tag/v" + version}
	}
	return status, nil
}
