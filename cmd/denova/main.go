package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/api"
	"denova/internal/app"
	"denova/internal/buildinfo"
	"denova/internal/observability"
	"denova/internal/portablepath"
	"denova/internal/update"

	"github.com/gofrs/flock"
	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	logFileName          = "denova.log"
	logFileMaxMB         = 16
	logFileMaxBackups    = 4
	logFileMaxAgeDays    = 14
	logDirectoryMaxMB    = logFileMaxMB * (logFileMaxBackups + 1)
	logDirectoryMaxFiles = logFileMaxBackups + 1
)

var errDataDirectoryInUse = errors.New("data directory is already in use by another Denova process")

func main() {
	if slices.ContainsFunc(os.Args[1:], func(a string) bool { return a == "--version" || a == "-version" }) {
		fmt.Println(buildinfo.Version)
		return
	}
	if buildinfo.Distribution == "desktop" {
		if err := runDesktop(); err != nil {
			fmt.Fprintf(os.Stderr, "Desktop backend failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	startupStarted, ctx := time.Now(), context.Background()
	logPath, logOutput, closeLog := setupLogging("./log")
	defer closeLog()
	observability.ConfigureStructuredLogging(logOutput)
	slog.InfoContext(ctx, "startup_logging_initialized", "current_file", logPath, "duration_ms", float64(time.Since(startupStarted))/float64(time.Millisecond))

	finishStage := observability.StartStartupStage(ctx, "update_recovery")
	recovering, err := update.PrepareStartup()
	finishStage(err)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Update recovery failed: %v\n", err)
		os.Exit(1)
	}
	if recovering {
		return
	}

	finishStage = observability.StartStartupStage(ctx, "configuration")
	cfg := config.Load()
	finishStage(nil)
	var (
		workspace            string
		dev, devMode, noOpen bool
		port                 = portOrDefault(cfg.BackendPort, "7789")
		frontendPort         = portOrDefault(cfg.FrontendPort, "7788")
	)
	flag.StringVar(&workspace, "workspace", "", "workspace directory (defaults to the last opened workspace)")
	flag.StringVar(&port, "port", port, "HTTP server port")
	flag.StringVar(&frontendPort, "frontend-port", frontendPort, "frontend development server port")
	flag.BoolVar(&dev, "dev", false, "start the Vite frontend development server")
	flag.BoolVar(&devMode, "dev-mode", false, "enable development diagnostics for scripts/bootstrap.sh")
	flag.BoolVar(&noOpen, "no-open", false, "do not open a browser after startup")
	flag.Parse()

	cfg.DevMode = dev || devMode
	agentrun.SetModelInputLoggingEnabled(cfg.DevMode && cfg.LLMInputLogEnabled)
	agentrun.SetTraceRuntimeConfig(cfg.TraceCaptureLevel, cfg.TraceExporter, cfg.TraceRetentionRuns)
	agentrun.SetTraceContentCaptureEnabled(cfg.Labs.DeveloperMode)

	requestedPort, listenHost := port, config.HTTPListenHost(cfg.AllowLANAccess)
	finishStage = observability.StartStartupStage(ctx, "backend_listener")
	listener, port, err := reserveBackendListener(listenHost, requestedPort, !portWasExplicitlySet(os.Args[1:]))
	finishStage(err)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: explicitly specified port %s is unavailable: %v\nRelease the port or choose another --port value. Press any key (or Enter) to exit.\n", requestedPort, err)
		slog.WarnContext(ctx, fmt.Sprintf("[startup] explicitly specified HTTP port is unavailable port=%s err=%v", requestedPort, err))
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		os.Exit(1)
	}
	defer func() { _ = listener.Close() }()
	if port != requestedPort {
		fmt.Fprintf(os.Stderr, "Notice: port %s is in use; switched to %s.\n", requestedPort, port)
		slog.WarnContext(ctx, fmt.Sprintf("[startup] HTTP port %s is unavailable; switched to %s", requestedPort, port))
	}
	cfg.RuntimeWebPort, _ = strconv.Atoi(port)
	if dev {
		frontendPort = selectFrontendPort(listenHost, frontendPort, port)
		if runtimeWebPort, err := strconv.Atoi(frontendPort); err == nil {
			cfg.RuntimeWebPort = runtimeWebPort
		}
	}
	if ws := cmp.Or(workspace, os.Getenv("DENOVA_WORKSPACE"), os.Getenv("NOVA_WORKSPACE")); ws != "" {
		cfg.Workspace, cfg.ResumeLastWorkspace = ws, false
	}
	cfg.SkillsDir = resolveSkillsDir(cfg.SkillsDir)
	releaseData, err := acquireDataDirectory(cfg.DataDir())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Cannot open Denova data: %v\n", err)
		os.Exit(1)
	}
	defer releaseData()

	finishStage = observability.StartStartupStage(ctx, "application")
	application, err := app.New(ctx, cfg)
	finishStage(err)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to initialize application: %v\n", err)
		os.Exit(1)
	}
	defer application.Close()
	application.StartAnalytics(buildinfo.Version)

	finishStage = observability.StartStartupStage(ctx, "http_setup")
	srv := api.NewServerWithListener(application, port, listener)
	finishStage(nil)

	url, frontendURL := "http://localhost:"+port, "http://localhost:"+frontendPort
	fmt.Printf("\n  Denova AI Creation Tool\n  ─────────────────────\n  Backend: %s\n", url)
	if dev {
		fmt.Printf("  Frontend: %s\n", frontendURL)
	}
	if cfg.AllowLANAccess {
		if dev {
			fmt.Printf("  LAN frontend: http://%s:%s\n", config.LANAddress(), frontendPort)
		} else {
			fmt.Printf("  LAN backend: http://%s:%s\n", config.LANAddress(), port)
		}
	}
	fmt.Printf("  Workspace: %s\n  Press Ctrl+C to stop\n\n", application.Workspace())

	if dev {
		runBackground("vite-dev-server", func() { startViteDev(frontendPort, listenHost, port) })
	}
	if !noOpen {
		targetURL, scope := url, "open-backend"
		if dev {
			targetURL, scope = frontendURL, "open-frontend"
		}
		runBackground(scope, func() {
			finish := observability.StartStartupStage(context.Background(), "browser_launch")
			finish(launchBrowser(targetURL))
		})
	}
	runBackground("update-readiness", func() {
		if err := update.ConfirmReady(ctx, url, buildinfo.Version); err != nil {
			slog.ErrorContext(ctx, "update_readiness_failed", "error", err)
		}
	})
	slog.InfoContext(ctx, "startup_prepared", "duration_ms", float64(time.Since(startupStarted))/float64(time.Millisecond))
	// Resolve engine readiness in the background so the first model menu already
	// shows real state. Probes are serialized and cached per engine.
	runBackground("agent-runtime-warmup", func() { application.WarmUpAgentRuntimes(ctx) })
	srv.Run()
}

// runBackground is the process-entry goroutine boundary. A development helper
// or browser launcher must never bring down the long-lived backend on panic.
func runBackground(scope string, run func()) {
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[startup] background task panic recovered scope=%s err=%v", scope, recovered))
			}
		}()
		if run != nil {
			run()
		}
	}()
}

func startViteDev(port, host, backendPort string) {
	webDir := cmp.Or(existingDir("./web"), existingDir(bundledPath("web")))
	if webDir == "" {
		fmt.Fprintf(os.Stderr, "Warning: web/ directory not found; skipping the frontend development server\n")
		return
	}
	args := []string{"dev", "--port", port, "--host"}
	// Let Node choose a dual-stack listener for LAN access. Binding only IPv4
	// makes localhost clients wait for IPv6 fallback on each new connection.
	if host != config.LANHTTPHost {
		args = append(args, host)
	}
	cmd := exec.Command("pnpm", args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = webDir, os.Stdout, os.Stderr
	cmd.Env = setEnvValue(setEnvValue(os.Environ(), "DENOVA_BACKEND_PORT", backendPort), "DENOVA_FRONTEND_PORT", port)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Vite development server exited: %v\n", err)
	}
}

func setEnvValue(base []string, key, value string) []string {
	prefix := key + "="
	env := slices.DeleteFunc(slices.Clone(base), func(item string) bool { return strings.HasPrefix(item, prefix) })
	return append(env, prefix+value)
}

func portOrDefault(port int, fallback string) string {
	if port > 0 {
		return strconv.Itoa(port)
	}
	return fallback
}

// reserveDesktopBackendListener binds a stable port when LAN remote access is
// enabled so mobile bookmarks and 30-day session cookies survive Desktop restarts,
// while keeping an ephemeral loopback port for local-only Desktop sessions.
func reserveDesktopBackendListener(cfg *config.Config) (net.Listener, string, error) {
	if cfg == nil || !cfg.AllowLANAccess {
		return reserveBackendListener(config.LocalHTTPHost, "0", false)
	}
	preferred := portOrDefault(cfg.BackendPort, "7789")
	listener, port, err := reserveBackendListener(config.LANHTTPHost, preferred, true)
	if err == nil {
		if port != preferred {
			slog.Warn("[startup] desktop LAN port unavailable; switched to fallback port", "preferred_port", preferred, "port", port)
		}
		return listener, port, nil
	}
	slog.Warn("[startup] desktop LAN port range exhausted; falling back to ephemeral port", "preferred_port", preferred, "error", err)
	return reserveBackendListener(config.LANHTTPHost, "0", false)
}

// reserveBackendListener atomically claims the selected HTTP port so another
// process cannot take it between availability detection and server startup.
func reserveBackendListener(host, preferred string, autoPick bool) (net.Listener, string, error) {
	if listener, err := listenOnPort(host, preferred); err == nil {
		_, actualPort, _ := net.SplitHostPort(listener.Addr().String())
		return listener, actualPort, nil
	} else if !autoPick {
		return nil, preferred, err
	} else if ln, port, findErr := probeAvailablePort(host, preferred, 20); findErr == nil {
		return ln, port, nil
	} else {
		return nil, preferred, fmt.Errorf("%w: %w", findErr, err)
	}
}

func listenOnPort(host, port string) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort(host, port))
}

func portWasExplicitlySet(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-port" || arg == "--port" || strings.HasPrefix(arg, "-port=") || strings.HasPrefix(arg, "--port=") {
			return true
		}
	}
	return false
}

// selectFrontendPort probes the frontend's listen address, preserving local-only
// access even for temporary listeners that can trigger Windows firewall prompts.
func selectFrontendPort(host, preferred string, reservedPorts ...string) string {
	if !portReserved(preferred, reservedPorts...) {
		if ln, err := listenOnPort(host, preferred); err == nil {
			_ = ln.Close()
			return preferred
		}
	}
	next, err := findAvailablePort(host, preferred, 20, reservedPorts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: frontend port %s is unavailable and automatic selection failed: %v\n", preferred, err)
		slog.ErrorContext(context.Background(), fmt.Sprintf("[startup] frontend port %s is unavailable and automatic selection failed err=%v", preferred, err))
		return preferred
	}
	fmt.Fprintf(os.Stderr, "Notice: frontend port %s is in use; switched to %s\n", preferred, next)
	slog.InfoContext(context.Background(), fmt.Sprintf("[startup] frontend port %s is unavailable; switched to %s", preferred, next))
	return next
}

func findAvailablePort(host, preferred string, attempts int, reservedPorts ...string) (string, error) {
	ln, port, err := probeAvailablePort(host, preferred, attempts, reservedPorts...)
	if err != nil {
		return "", err
	}
	_ = ln.Close()
	return port, nil
}

func probeAvailablePort(host, preferred string, attempts int, reservedPorts ...string) (net.Listener, string, error) {
	start, err := strconv.Atoi(preferred)
	if err != nil || start <= 0 || start > 65535 {
		return nil, "", fmt.Errorf("invalid port %q", preferred)
	}
	end := min(start+attempts, 65535)
	for port := start + 1; port <= end; port++ {
		candidate := strconv.Itoa(port)
		if portReserved(candidate, reservedPorts...) {
			continue
		}
		if ln, err := listenOnPort(host, candidate); err == nil {
			return ln, candidate, nil
		}
	}
	return nil, "", fmt.Errorf("no available port found in %d-%d", start+1, end)
}

func portReserved(port string, reservedPorts ...string) bool {
	value, err := strconv.Atoi(port)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(reservedPorts, func(r string) bool { v, err := strconv.Atoi(r); return err == nil && v == value })
}

func bundledPath(parts ...string) string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(append([]string{filepath.Dir(exe)}, parts...)...)
}

func resolveSkillsDir(configured string) string {
	if dir := existingDir(configured); dir != "" {
		return dir
	}
	if configured != "" && cmp.Or(os.Getenv("DENOVA_SKILLS_DIR"), os.Getenv("NOVA_SKILLS_DIR")) != "" {
		return configured
	}
	for _, c := range []string{"./skills", bundledPath("skills"), bundledPath("..", "..", "skills")} {
		if dir := existingDir(c); dir != "" {
			return dir
		}
	}
	return configured
}

func existingDir(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if fi, err := os.Stat(clean); err == nil && fi.IsDir() {
		if abs, err := filepath.Abs(clean); err == nil {
			return abs
		}
		return clean
	}
	return ""
}

// Both distributions hold this OS lock until their application has closed.
// A process crash releases the lock; the file's presence is not ownership.
func acquireDataDirectory(root string) (func(), error) {
	if err := portablepath.CheckPath(root, "runtime/instance.lock"); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(root, "runtime"), 0o700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(root, "runtime", "instance.lock"), flock.SetPermissions(0o600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	if !locked {
		return nil, errDataDirectoryInUse
	}
	return func() {
		if err := lock.Unlock(); err != nil {
			slog.Error("data_directory_unlock_failed", "error", err)
		}
	}, nil
}

func setupLogging(dir string) (string, io.Writer, func()) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "warning: initialize log directory: %v\n", err)
		return "", os.Stderr, func() {}
	}
	path := filepath.Join(dir, logFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: initialize log file: %v\n", err)
		return "", os.Stderr, func() {}
	}
	if err := pruneLogDirectory(dir, logDirectoryMaxMB<<20, logDirectoryMaxFiles, path); err != nil {
		fmt.Fprintf(os.Stderr, "warning: prune old log files: %v\n", err)
	}
	writer := &lumberjack.Logger{
		Filename: path, MaxSize: logFileMaxMB, MaxBackups: logFileMaxBackups,
		MaxAge: logFileMaxAgeDays, LocalTime: true, Compress: true,
	}
	return path, io.MultiWriter(os.Stderr, writer), func() {
		if err := writer.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: close log file: %v\n", err)
		}
	}
}

type retainedLogFile struct {
	path, name string
	size       int64
	modTime    time.Time
}

func pruneLogDirectory(dir string, maxBytes int64, maxFiles int, currentPath string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	currentPath = filepath.Clean(currentPath)
	files := make([]retainedLogFile, 0, len(entries))
	var totalBytes int64
	for _, entry := range entries {
		name := strings.ToLower(strings.TrimSpace(entry.Name()))
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() || (!strings.HasSuffix(name, ".log") && !strings.HasSuffix(name, ".log.gz")) || filepath.Clean(path) == currentPath {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files = append(files, retainedLogFile{path: path, name: entry.Name(), size: info.Size(), modTime: info.ModTime()})
		totalBytes += info.Size()
	}
	slices.SortFunc(files, func(a, b retainedLogFile) int {
		return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.name, b.name))
	})
	var errs []error
	for len(files) > 0 && (len(files) > maxFiles || totalBytes > maxBytes) {
		oldest := files[0]
		files = files[1:]
		if err := os.Remove(oldest.path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", oldest.path, err))
			continue
		}
		totalBytes -= oldest.size
	}
	return errors.Join(errs...)
}

// The private pipe belongs to the desktop parent. Its closure cancels the
// backend even on Windows, where Unix process signals are unavailable.
type desktopCommand struct {
	ID     int    `json:"id"`
	Type   string `json:"type"`
	Token  string `json:"token,omitempty"`
	Origin string `json:"origin,omitempty"`
}

func runDesktop() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	_, output, closeLog := setupLogging("./log")
	defer closeLog()
	observability.ConfigureStructuredLogging(output)

	commands := make(chan desktopCommand)
	runBackground("desktop-control", func() {
		defer cancel()
		defer close(commands)
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var command desktopCommand
			if err := json.Unmarshal(scanner.Bytes(), &command); err != nil {
				return
			}
			select {
			case commands <- command:
			case <-ctx.Done():
				return
			}
		}
	})
	var start desktopCommand
	select {
	case start = <-commands:
	case <-ctx.Done():
		return ctx.Err()
	}
	if token, err := hex.DecodeString(start.Token); start.Type != "start" || err != nil || len(token) != 32 || (start.Origin != "mygo://localhost" && start.Origin != "http://mygo.localhost") {
		return errors.New("invalid desktop owner handshake")
	}
	cfg := config.Load()
	flags := flag.NewFlagSet("desktop-backend", flag.ContinueOnError)
	flags.BoolVar(&cfg.DevMode, "dev-mode", false, "enable development diagnostics")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	cfg.SkillsDir = resolveSkillsDir(cfg.SkillsDir)
	release, err := acquireDataDirectory(cfg.DataDir())
	if err != nil {
		return err
	}
	defer release()
	agentrun.SetTraceRuntimeConfig(cfg.TraceCaptureLevel, cfg.TraceExporter, cfg.TraceRetentionRuns)
	agentrun.SetTraceContentCaptureEnabled(cfg.Labs.DeveloperMode)
	listener, port, err := reserveDesktopBackendListener(cfg)
	if err != nil {
		return err
	}
	defer listener.Close()
	cfg.RuntimeWebPort, _ = strconv.Atoi(port)
	application, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer application.Close()
	application.StartAnalytics(buildinfo.Version)
	server := api.NewServerWithListener(application, port, listener)
	server.EnableDesktopAccess(start.Token, start.Origin)
	done := make(chan struct{})
	runBackground("desktop-server", func() {
		defer cancel()
		defer close(done)
		server.RunUntil(ctx)
	})
	// Drain HTTP before App.Close flushes journals and releases the data lock.
	defer func() { cancel(); <-done }()
	baseURL := "http://127.0.0.1:" + port
	if err := waitDesktopReady(ctx, baseURL); err != nil {
		return err
	}
	runBackground("agent-runtime-warmup", func() { application.WarmUpAgentRuntimes(ctx) })
	encoder := json.NewEncoder(os.Stdout)
	if err := encoder.Encode(map[string]any{"type": "ready", "url": baseURL, "version": buildinfo.Version, "locale": cfg.Language}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case command, ok := <-commands:
			if !ok {
				return nil
			}
			var result any
			var err error
			stop := false
			switch command.Type {
			case "inspect":
				result, err = application.DesktopActivity(ctx)
			case "shutdown":
				stop, result = true, map[string]bool{"stopping": true}
			default:
				err = fmt.Errorf("unsupported desktop command %q", command.Type)
			}
			response := map[string]any{"type": "reply", "id": command.ID, "result": result}
			if err != nil {
				response["error"] = err.Error()
			}
			if err := encoder.Encode(response); err != nil {
				return err
			}
			if stop {
				return nil
			}
		}
	}
}

func waitDesktopReady(ctx context.Context, baseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	client, ticker := &http.Client{Timeout: time.Second}, time.NewTicker(50*time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/auth/status", nil)
		if err != nil {
			return err
		}
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("desktop backend readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
