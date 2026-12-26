package desktop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"denova/internal/buildinfo"
	"denova/internal/desktop/locales"
	"denova/internal/update"
	"github.com/egoist/mygo"
	fetchplugin "github.com/egoist/mygo/plugins/fetch"
	"github.com/egoist/mygo/plugins/updater"
)

type preferences struct {
	DataDir             string                  `json:"dataDir"`
	Locale              string                  `json:"locale"`
	Theme               string                  `json:"theme"`
	Version             string                  `json:"version"`
	CompletedUpdate     *update.CompletedUpdate `json:"completedUpdate,omitempty"`
	BackgroundExplained bool                    `json:"backgroundExplained,omitempty"`
}

type shell struct {
	window              atomic.Pointer[mygo.Window]
	backend             atomic.Pointer[backend]
	tray                *mygo.Tray
	userData, resources string
	preferencesMu       sync.Mutex
	preferences         preferences
	operation           sync.Mutex
	startupMu           sync.Mutex
	startupCancel       context.CancelFunc
	allowQuit           atomic.Bool
	recovering          atomic.Bool
	shutdown            shutdownCoordinator
	hooks               shutdownHooks
}

func Run() error {
	mygo.App.SetName("Denova")
	if mygo.App.Version() == "" {
		mygo.App.SetVersion(buildinfo.Version)
	}
	userDataOverride := os.Getenv("DENOVA_DESKTOP_USER_DATA")
	for _, arg := range os.Args[1:] {
		if value, ok := strings.CutPrefix(arg, "--desktop-user-data="); ok && userDataOverride == "" {
			userDataOverride = value
		}
	}
	if userDataOverride != "" {
		dir, err := filepath.Abs(userDataOverride)
		if err != nil {
			return err
		}
		mygo.App.SetPath(mygo.PathUserData, dir)
		if arg := "--desktop-user-data=" + dir; !slices.Contains(os.Args[1:], arg) {
			os.Args = append(os.Args, arg)
		}
	}
	userData, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Join(userData, "log"), 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(userData, "log", "desktop.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	slog.SetDefault(slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{AddSource: true})))
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return err
	}
	s := &shell{userData: userData, resources: cmp.Or(os.Getenv("DENOVA_DESKTOP_RESOURCES"), resources)}
	if data, err := os.ReadFile(filepath.Join(userData, "desktop.json")); err == nil {
		if err = json.Unmarshal(data, &s.preferences); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.preferences.Locale == "" {
		s.preferences.Locale = "en-US"
		if strings.HasPrefix(mygo.App.Locale(), "zh") {
			s.preferences.Locale = "zh-CN"
		}
	}
	s.preferences.Theme = cmp.Or(s.preferences.Theme, "dark")
	if dir := os.Getenv("DENOVA_DIR"); dir != "" {
		if s.preferences.DataDir, err = filepath.Abs(dir); err != nil {
			return err
		}
	}
	hasQuitPID := slices.ContainsFunc(os.Args[1:], func(a string) bool { return strings.HasPrefix(a, "--quit-pid=") })
	if !mygo.App.RequestSingleInstanceLock() {
		if hasQuitPID {
			slog.Info("Desktop quit-pid forwarded to running instance", "args", os.Args[1:])
		}
		return nil
	}
	if hasQuitPID {
		slog.Warn("Desktop quit-pid found no running instance to forward to", "args", os.Args[1:])
		return nil
	}
	mygo.Theme.SetSource(mygo.ThemeSource(s.preferences.Theme))
	mygo.Use(updater.New(updater.Options{Interval: 6 * time.Hour, DisableAutomaticChecks: true}), fetchplugin.New(fetchplugin.Options{Client: &http.Client{Transport: s}, Allow: s.allowFetch}))
	mygo.BindAs("Desktop", &Bridge{shell: s})
	if err := mygo.Protocol.Handle("mygo", http.HandlerFunc(s.serve)); err != nil {
		return err
	}
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		slog.Info("Desktop quit requested", "allowed", s.allowQuit.Load(), "shutdown_phase", s.shutdown.currentPhase().String())
		if s.allowQuit.Load() {
			return
		}
		// Never block the OS main thread in OnBeforeQuit; delegate draft flush,
		// backend inspection, and bounded teardown to the async coordinator.
		e.PreventDefault()
		s.requestShutdown(shutdownTriggerQuit)
	})
	mygo.App.OnQuit(func() {
		// Safety net if OnQuit runs without passing through the coordinator.
		if b := s.backend.Swap(nil); b != nil {
			b.stopWithTimeout(2*time.Second, time.Second, nil)
		}
		slog.Info("Desktop shutdown completed")
	})
	mygo.App.OnWindowAllClosed(func() {})
	mygo.App.OnActivate(func(bool) { s.focus() })
	mygo.App.OnSecondInstance(func(args []string, _ string) {
		for _, arg := range args {
			if strings.HasPrefix(arg, "--quit-pid=") {
				if arg == fmt.Sprintf("--quit-pid=%d", os.Getpid()) {
					slog.Info("Desktop restart quit requested")
					s.requestShutdown(shutdownTriggerRestartPID)
				}
				return
			}
		}
		s.focus()
	})
	mygo.App.WhenReady(func() { s.async("startup", s.startup) })

	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan struct{})
	defer close(done)
	s.async("signals", func() error {
		for {
			select {
			case <-signals:
				s.requestShutdown(shutdownTriggerSignal)
			case <-done:
				return nil
			}
		}
	})
	return mygo.App.Run()
}

func (s *shell) startup() error {
	if s.preferences.DataDir == "" {
		resp, err := mygo.Dialog.Message(mygo.MessageOptions{Title: s.t("dataTitle"), Message: s.t("dataMessage"), Detail: s.t("dataDetail"), Buttons: []string{s.t("useDefault"), s.t("choose"), s.t("quit")}, CancelButton: 2})
		if err != nil {
			return err
		}
		switch resp.Button {
		case 0:
			home, _ := os.UserHomeDir()
			s.preferences.DataDir = filepath.Join(home, ".denova")
		case 1:
			ok, err := s.chooseData()
			if err != nil || !ok {
				if err == nil {
					s.quitNow()
				}
				return err
			}
		default:
			s.quitNow()
			return nil
		}
	}
	if err := s.updatePrefs(func(*preferences) bool { return true }); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		icon, err := os.ReadFile(filepath.Join(s.resources, "tray.png"))
		if err != nil {
			return err
		}
		if s.tray, err = mygo.NewTray(mygo.TrayOptions{Icon: icon, ToolTip: "Denova"}); err != nil {
			return err
		}
		s.tray.OnClick(s.focus)
	}
	ctx, finishStartup := s.beginStartup()
	defer finishStartup()
	s.operation.Lock()
	if s.allowQuit.Load() || s.shutdown.isActive() {
		s.operation.Unlock()
		return nil
	}
	startErr := s.start(ctx)
	s.operation.Unlock()
	if startErr != nil && !s.allowQuit.Load() && !s.shutdown.isActive() {
		s.recover(startErr)
	}
	return nil
}

func (s *shell) beginStartup() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	s.startupMu.Lock()
	if s.allowQuit.Load() || s.shutdown.isActive() {
		cancel()
	} else {
		s.startupCancel = cancel
	}
	s.startupMu.Unlock()
	return ctx, func() {
		cancel()
		s.startupMu.Lock()
		s.startupCancel = nil
		s.startupMu.Unlock()
	}
}

func (s *shell) cancelStartup() {
	s.startupMu.Lock()
	cancel := s.startupCancel
	s.startupMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *shell) prefs() preferences {
	s.preferencesMu.Lock()
	defer s.preferencesMu.Unlock()
	return s.preferences
}

func (s *shell) updatePrefs(fn func(*preferences) bool) error {
	s.preferencesMu.Lock()
	defer s.preferencesMu.Unlock()
	if !fn(&s.preferences) {
		return nil
	}
	data, err := json.Marshal(s.preferences)
	if err != nil {
		return err
	}
	file := filepath.Join(s.userData, "desktop.json")
	if err = os.WriteFile(file+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

func (s *shell) t(key string) string {
	return locales.Catalog.Format(s.prefs().Locale, key, nil)
}

func (s *shell) quitNow() {
	s.requestShutdown(shutdownTriggerImmediate)
}

func (s *shell) async(name string, fn func() error) {
	go func() {
		fail := func(err error) {
			s.showError(err)
			if name == "startup" {
				s.quitNow()
			}
		}
		defer func() {
			if p := recover(); p != nil {
				fail(fmt.Errorf("%s panic: %v", name, p))
			}
		}()
		if err := fn(); err != nil {
			fail(fmt.Errorf("%s: %w", name, err))
		}
	}()
}

func (s *shell) showError(err error) {
	slog.Error("Desktop operation failed", "error", err)
	_, _ = mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageError, Message: s.t("operationFailed"), Buttons: []string{s.t("ok")}})
}

func (s *shell) focus() {
	if w := s.window.Load(); w != nil && !w.IsDestroyed() {
		w.Restore()
		w.Show()
		w.Focus()
	}
}

func (s *shell) chooseDirectory(initial string) (DirectorySelection, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: s.window.Load(), Title: s.t("dataTitle"), DefaultPath: initial, Directory: true, CreateDirectories: true})
	if err != nil {
		return DirectorySelection{}, err
	}
	if len(paths) == 0 {
		return DirectorySelection{Canceled: true}, nil
	}
	return DirectorySelection{Path: paths[0]}, nil
}

func (s *shell) chooseData() (bool, error) {
	selection, err := s.chooseDirectory(s.prefs().DataDir)
	if err != nil || selection.Canceled {
		return false, err
	}
	err = s.updatePrefs(func(p *preferences) bool { p.DataDir = selection.Path; return true })
	return err == nil, err
}

func (s *shell) quit() error {
	s.requestShutdown(shutdownTriggerQuit)
	return nil
}

func (s *shell) changeData(ctx context.Context) error {
	done := s.requestShutdown(shutdownTriggerChangeData)
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *shell) menus() {
	action := func(key string, fn func() error) *mygo.MenuItem {
		return &mygo.MenuItem{ID: key, Label: s.t(key), Click: func(*mygo.MenuItem, *mygo.Window) {
			slog.Info("Desktop menu action", "action", key)
			s.async(key, fn)
		}}
	}
	items := []*mygo.MenuItem{
		{Role: mygo.RoleAbout, Label: s.t("about")},
		updater.MenuItem(),
		action("open", func() error { s.focus(); return nil }),
		action("data", func() error { return s.changeData(context.Background()) }),
		action("logs", func() error { return mygo.Shell.OpenPath(filepath.Join(s.userData, "log")) }),
		{Type: mygo.MenuItemSeparator},
	}
	if runtime.GOOS == "darwin" {
		items = append(items, &mygo.MenuItem{Role: mygo.RoleHide, Label: s.t("hide")})
	}
	quit := action("quit", s.quit)
	quit.Accelerator = "CmdOrCtrl+Q"
	items = append(items, quit)
	roles := func(names ...string) []*mygo.MenuItem {
		result := make([]*mygo.MenuItem, len(names))
		for i, name := range names {
			key := name
			if name == "togglefullscreen" {
				key = "fullscreen"
			}
			result[i] = &mygo.MenuItem{Role: mygo.MenuRole(name), Label: s.t(key)}
		}
		return result
	}
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{ID: "application", Label: "Denova", Submenu: items},
		{ID: "edit", Label: s.t("edit"), Submenu: roles("undo", "redo", "cut", "copy", "paste", "selectAll")},
		{ID: "view", Label: s.t("view"), Submenu: roles("reload", "resetZoom", "zoomIn", "zoomOut", "togglefullscreen", "minimize")},
	}))
	if s.tray != nil {
		var tray []*mygo.MenuItem
		for _, item := range items {
			if item.Role == "" {
				tray = append(tray, item)
			}
		}
		s.tray.SetMenu(mygo.NewMenu(tray))
	}
}

func (s *shell) start(ctx context.Context) error {
	b, err := startBackend(ctx, s.resources, s.userData, s.prefs().DataDir, desktopOrigin(), mygo.IsDev() || slices.Contains(os.Args[1:], "--dev-mode"))
	if err != nil {
		return err
	}
	s.backend.Store(b)
	cleanupBackend := func() {
		if s.backend.CompareAndSwap(b, nil) {
			b.stop()
		}
	}
	var locale string
	version := mygo.App.Version()
	if err = s.updatePrefs(func(p *preferences) bool {
		if b.locale == "en-US" || b.locale == "zh-CN" {
			p.Locale = b.locale
		}
		if p.Version != "" && p.Version != version {
			p.CompletedUpdate = &update.CompletedUpdate{ID: "desktop-" + version, PreviousVersion: p.Version, Version: version, CompletedAt: time.Now().UTC()}
		}
		p.Version, locale = version, p.Locale
		return true
	}); err != nil {
		cleanupBackend()
		return err
	}
	if _, statErr := os.Stat(filepath.Join(s.userData, "updater.json")); errors.Is(statErr, os.ErrNotExist) {
		var a activity
		if err := b.request(ctx, "inspect", &a); err != nil {
			cleanupBackend()
			return err
		}
		updater.SetAutomaticDownloads(a.Policy.Download)
		updater.SetAutomaticChecks(a.Policy.Check)
	}
	options := mygo.WindowOptions{Title: "Denova", Width: 1280, Height: 850, MinWidth: 480, MinHeight: 480, Hidden: true, BackgroundColor: "#09090b", Page: mygo.PageOptions{BackgroundThrottling: backgroundThrottling, PreloadScript: s.preloadScript(b)}}
	switch runtime.GOOS {
	case "darwin":
		options.TitleBarStyle, options.TitleBarHeight = mygo.TitleBarHidden, 48
		options.TrafficLightPosition = &mygo.Point{X: 12, Y: 17}
	case "windows":
		options.TitleBarStyle, options.TitleBarHeight, options.AutoHideMenuBar = mygo.TitleBarHidden, 40, true
	}
	w := mygo.NewWindow(options)
	if runtime.GOOS == "windows" {
		icon, iconErr := os.ReadFile(filepath.Join(s.resources, "icon.png"))
		if iconErr == nil {
			iconErr = w.SetIcon(icon)
		}
		if iconErr != nil {
			slog.Error("Desktop window icon failed", "error", iconErr)
		}
	}
	if old := s.window.Swap(w); old != nil {
		old.Destroy()
	}
	w.Page().SetPermissionHandler(func(mygo.PermissionRequest) bool { return false })
	w.Page().SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions { openExternal(req.URL); return nil })
	w.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
		if !ownPage(e.URL) {
			e.PreventDefault()
			openExternal(e.URL)
		}
	})
	w.Page().OnRenderProcessGone(func(reason string) {
		s.async("renderer recovery", func() error { s.recover(fmt.Errorf("renderer exited: %s", reason)); return nil })
	})
	w.OnClose(func(e *mygo.CloseEvent) {
		if s.allowQuit.Load() {
			return
		}
		e.PreventDefault()
		w.Hide()
		if runtime.GOOS == "windows" {
			s.async("background notice", func() error {
				var show bool
				err := s.updatePrefs(func(p *preferences) bool { show = !p.BackgroundExplained; p.BackgroundExplained = true; return true })
				if show {
					_ = mygo.NewNotification(mygo.NotificationOptions{Title: s.t("background"), Body: s.t("backgroundDetail")}).Show()
				}
				return err
			})
		}
	})
	w.OnReadyToShow(s.focus)
	w.Page().OnDidFinishLoad(func() { slog.Info("Desktop page loaded", "url", w.Page().URL(), "webview_pid", w.Page().ProcessID()) })
	mygo.RunOnMain(func() {
		mygo.App.SetLocale(locale)
		s.menus()
	})
	if err = w.Page().LoadURL("mygo://localhost/"); err != nil {
		cleanupBackend()
		return err
	}
	s.async("backend monitor", func() error {
		<-b.done
		if !b.stopping.Load() && !s.allowQuit.Load() && !s.shutdown.isActive() {
			s.recover(fmt.Errorf("backend exited: %v", b.err))
		}
		return nil
	})
	slog.Info("Desktop ready", "backend_pid", b.cmd.Process.Pid, "version", version)
	return nil
}

func openExternal(raw string) {
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
		if err = mygo.Shell.OpenExternal(raw); err != nil {
			slog.Error("Open external link failed", "error", err)
		}
	}
}

func (s *shell) recover(cause error) {
	if s.allowQuit.Load() || s.shutdown.isActive() || !s.recovering.CompareAndSwap(false, true) {
		return
	}
	defer s.recovering.Store(false)
	slog.Error("Desktop backend unavailable", "error", cause)
	s.operation.Lock()
	if b := s.backend.Swap(nil); b != nil {
		b.stop()
	}
	s.operation.Unlock()
	for !s.allowQuit.Load() && !s.shutdown.isActive() {
		result, err := mygo.Dialog.Message(mygo.MessageOptions{Type: mygo.MessageError, Message: s.t("failure"), Detail: s.t("failureDetail"), Buttons: []string{s.t("retry"), s.t("logs"), s.t("choose"), s.t("quit")}, CancelButton: 3})
		if s.allowQuit.Load() || s.shutdown.isActive() {
			return
		}
		if err != nil || result.Button == 3 {
			s.quitNow()
			return
		}
		if result.Button == 1 {
			_ = mygo.Shell.OpenPath(filepath.Join(s.userData, "log"))
			continue
		}
		if result.Button == 2 {
			if ok, err := s.chooseData(); err != nil {
				slog.Error("Select data directory failed", "error", err)
				continue
			} else if !ok {
				continue
			}
		}
		ctx, finishStartup := s.beginStartup()
		s.operation.Lock()
		if s.allowQuit.Load() || s.shutdown.isActive() {
			s.operation.Unlock()
			finishStartup()
			return
		}
		err = s.start(ctx)
		s.operation.Unlock()
		finishStartup()
		if err == nil {
			return
		}
		slog.Error("Desktop recovery failed", "error", err)
	}
}
