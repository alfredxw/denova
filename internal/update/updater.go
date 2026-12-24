package update

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"denova/internal/localfs"
)

const (
	updateDataDirName      = ".denova-updates"
	releasePackageRootName = "denova"
	manifestFileName       = "manifest.json"
	pendingManifestRefName = "pending-manifest.json"
	applyLogFileName       = "apply.log"
	defaultWaitInterval    = 500 * time.Millisecond
	applyRestartDelay      = 500 * time.Millisecond
	applyHandoffTimeout    = 5 * time.Second
	readyTimeout           = 90 * time.Second
)

// applyManifest is the updater contract written by Denova and consumed by
// denova-updater. Only transaction data is persisted; runtime paths are derived
// from the manifest's location, so the whole installation remains portable.
type applyManifest struct {
	ID                string   `json:"id,omitempty"`
	State             Phase    `json:"state,omitempty"`
	Error             string   `json:"error,omitempty"`
	PreviousVersion   string   `json:"previous_version,omitempty"`
	OriginalEntries   []string `json:"original_entries,omitempty"`
	ExecutableName    string   `json:"executable_name"`
	SourceDir         string   `json:"-"`
	InstallDir        string   `json:"-"`
	BackupDir         string   `json:"-"`
	CurrentPID        int      `json:"current_pid"`
	TargetExecutable  string   `json:"-"`
	UpdaterExecutable string   `json:"-"`
	RelaunchArgs      []string `json:"relaunch_args"`
	Version           string   `json:"version"`
	LogPath           string   `json:"-"`
}

type pendingManifestRef struct {
	ManifestPath string `json:"manifest_path"`
}

type UpdaterOptions struct {
	ProcessAlive func(int) bool
	StartProcess func(string, []string, []string) error
	LogOutput    io.Writer
	ReadyTimeout time.Duration
}

type applySchedule struct {
	manifestPath, updaterExe string
	shutdown                 func()
	delay                    time.Duration
	start                    func(exe string, args, env []string) error
	exit                     func(int)
	sleep                    func(time.Duration)
	logger                   *slog.Logger
}

type replaceEntry struct {
	Source, Target, Backup string
	Dir, Optional          bool
}

func (a applySchedule) run(ctx context.Context) error {
	if _, err := os.Stat(a.updaterExe); err != nil {
		return fmt.Errorf("start updater: %w", err)
	}
	if _, err := os.Stat(a.manifestPath); err != nil {
		return fmt.Errorf("update manifest is missing: %w", err)
	}
	delay := cmp.Or(a.delay, applyRestartDelay)
	if a.start == nil {
		a.start = startApplyProcess
	}
	if a.exit == nil {
		a.exit = os.Exit
	}
	if a.sleep == nil {
		a.sleep = time.Sleep
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.logger == nil {
		a.logger = slog.Default()
	}
	if err := a.start(a.updaterExe, []string{a.updaterExe, "--manifest", a.manifestPath}, append([]string(nil), os.Environ()...)); err != nil {
		return err
	}
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				a.logger.ErrorContext(ctx, "updater_schedule_panic_recovered", "error", recovered)
			}
		}()
		a.logger.InfoContext(ctx, "updater_scheduled", "executable", a.updaterExe, "manifest", a.manifestPath, "delay", delay)
		a.sleep(delay)
		if a.shutdown != nil {
			a.shutdown()
		}
		a.exit(0)
	}()
	return nil
}

func (s *Service) Apply(ctx context.Context, shutdown func(), port int, expectedID string) (ApplyResult, error) {
	var result ApplyResult
	err := s.withLockedOperation("", func(_ Status, releaseFileLock func()) error {
		manifestPath, manifest, err := s.pendingManifest()
		if err != nil {
			return err
		}
		if manifest.State != PhaseStaged || manifest.ID != expectedID {
			return fmt.Errorf("no staged update to apply")
		}
		manifest.CurrentPID, manifest.RelaunchArgs = os.Getpid(), relaunchArgs(os.Args, s.executablePath)
		if port > 0 {
			manifest.RelaunchArgs = append(manifest.RelaunchArgs, "--port", fmt.Sprint(port))
		}
		if err := setPhase(manifestPath, &manifest, phaseWaiting, nil); err != nil {
			return err
		}
		releaseFileLock()
		if err := (applySchedule{manifestPath: manifestPath, updaterExe: manifest.UpdaterExecutable, shutdown: shutdown}).run(ctx); err != nil {
			unlock, lockErr := lockInstallation(manifest.InstallDir)
			if lockErr != nil {
				return errors.Join(err, lockErr)
			}
			defer unlock()
			return errors.Join(err, setPhase(manifestPath, &manifest, PhaseStaged, err))
		}
		result = ApplyResult{Status: "restarting", ID: manifest.ID, Version: manifest.Version, LogPath: manifest.LogPath}
		return nil
	})
	return result, err
}

func startApplyProcess(executable string, args, env []string) error {
	manifestPath := args[len(args)-1]
	if err := os.Remove(manifestPath + ".accepted"); err != nil && !os.IsNotExist(err) {
		return err
	}
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, args[min(1, len(args)):]...)
	cmd.Env = env
	output, err := os.OpenFile(manifest.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open updater output log %s: %w", manifest.LogPath, err)
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), applyHandoffTimeout)
	defer cancel()
	if err := pollUntil(ctx, 50*time.Millisecond, func() (bool, error) {
		var id string
		return readJSONFile(manifestPath+".accepted", &id) == nil && id == manifest.ID, nil
	}); err == nil {
		_ = cmd.Process.Release()
		return nil
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return fmt.Errorf("updater did not acknowledge handoff; see %s", manifest.LogPath)
}

func PrepareStartup() (bool, error) {
	executable, err := os.Executable()
	if err != nil {
		return false, err
	}
	path, err := readPendingManifestRef(updateDataDir(filepath.Dir(executable)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m, err := readManifest(path)
	if err != nil || m.State == PhaseStaged || m.State == phaseSucceeded || m.State == phaseFailed ||
		(m.State == phaseStarting && os.Getenv("DENOVA_UPDATE_ID") == m.ID && os.Getenv("DENOVA_UPDATE_MANIFEST") == path) {
		return false, err
	}
	unlock, err := lockInstallation(m.InstallDir)
	if err != nil {
		return false, err
	}
	if m, err = readManifest(path); err != nil {
		unlock()
		return false, err
	}
	switch m.State {
	case PhaseStaged, phaseSucceeded, phaseFailed:
		unlock()
		return false, nil
	case phaseStarting:
		var readyID string
		if readJSONFile(path+".ready", &readyID) == nil && readyID == m.ID {
			err = setPhase(path, &m, phaseSucceeded, nil)
		} else {
			err = setPhase(path, &m, phaseFailed, fmt.Errorf("update startup was interrupted; inspect %s", m.LogPath))
		}
		unlock()
		return false, err
	case phaseWaiting, phaseBackingUp:
		err = setPhase(path, &m, phaseFailed, fmt.Errorf("update interrupted in phase %s; inspect %s", m.State, m.LogPath))
		unlock()
		return false, err
	case phaseApplying, phaseRollingBack:
		m.CurrentPID = os.Getpid()
		err = writeManifest(path, m)
		unlock()
		if err != nil {
			return false, err
		}
		err = startApplyProcess(m.UpdaterExecutable, []string{m.UpdaterExecutable, "--manifest", path}, os.Environ())
		return err == nil, err
	default:
		unlock()
		return false, fmt.Errorf("unsupported update phase %q", m.State)
	}
}

func ConfirmReady(ctx context.Context, baseURL, version string) error {
	path, id := os.Getenv("DENOVA_UPDATE_MANIFEST"), os.Getenv("DENOVA_UPDATE_ID")
	if path == "" || id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	if err := pollUntil(ctx, 200*time.Millisecond, func() (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/update/status", nil)
		if err != nil {
			return false, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return false, nil
		}
		var status Status
		decodeErr := json.NewDecoder(resp.Body).Decode(&status)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK && decodeErr == nil && status.ID == id && status.Phase == phaseStarting && sameVersion(status.CurrentVersion, version) && sameVersion(status.Version, version) {
			return true, writeJSONFile(path+".ready", id, 0o600)
		}
		return false, nil
	}); err != nil {
		return fmt.Errorf("confirm update readiness: %w", err)
	}
	return nil
}

func RunUpdater(ctx context.Context, manifestPath string, options UpdaterOptions) (resultErr error) {
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	logger, closeLog, err := updaterLogger(manifest.LogPath, options.LogOutput)
	if err != nil {
		return err
	}
	defer closeLog()
	defer func() {
		if resultErr != nil {
			logger.ErrorContext(ctx, "updater_failed", "error", resultErr)
		}
	}()
	unlock, err := lockInstallation(manifest.InstallDir)
	if err != nil {
		return err
	}
	defer unlock()
	if manifest, err = readManifest(manifestPath); err != nil {
		return err
	}
	logger.InfoContext(ctx, "updater_started", "manifest", manifestPath, "version", manifest.Version)
	step := func(phase Phase, cause error) error { return setPhase(manifestPath, &manifest, phase, cause) }
	switch manifest.State {
	case PhaseStaged, phaseWaiting:
		if err := validateApplyManifest(manifest); err != nil {
			_ = step(phaseFailed, err)
			return err
		}
		if err := step(phaseWaiting, nil); err != nil {
			return err
		}
	case phaseApplying, phaseRollingBack:
	default:
		return fmt.Errorf("cannot run updater in state %q", manifest.State)
	}
	if err := writePendingManifestRef(updateDataDir(manifest.InstallDir), manifestPath); err != nil {
		return err
	}
	if err := writeJSONFile(manifestPath+".accepted", manifest.ID, 0o600); err != nil {
		return err
	}
	if err := waitForProcessExit(ctx, manifest.CurrentPID, options, logger); err != nil {
		if manifest.State == phaseWaiting {
			_ = step(phaseFailed, err)
		}
		return err
	}
	restore := func(cause error) error {
		if err := step(phaseRollingBack, cause); err != nil {
			return errors.Join(cause, err)
		}
		if err := rollbackUpdate(ctx, manifest, logger); err != nil {
			return errors.Join(cause, err)
		}
		if err := step(phaseFailed, cause); err != nil {
			return errors.Join(cause, err)
		}
		return errors.Join(cause, startRelaunch(ctx, manifestPath, manifest, options, logger))
	}
	if manifest.State == phaseApplying || manifest.State == phaseRollingBack {
		return restore(fmt.Errorf("recovered an interrupted update; previous program files restored"))
	}
	if err := step(phaseBackingUp, nil); err != nil {
		return err
	}
	if err := backupUpdate(&manifest); err != nil {
		_ = step(phaseFailed, err)
		return errors.Join(err, startRelaunch(ctx, manifestPath, manifest, options, logger))
	}
	if err := step(phaseApplying, nil); err != nil {
		return err
	}
	if err := applyStagedUpdate(ctx, manifest, logger); err != nil {
		return restore(err)
	}
	if err := step(phaseStarting, nil); err != nil {
		return restore(err)
	}
	if err := startRelaunch(ctx, manifestPath, manifest, options, logger); err != nil {
		return restore(err)
	}
	if err := waitForReady(ctx, manifestPath, manifest, options); err != nil {
		_ = step(phaseFailed, err)
		return err
	}
	if err := step(phaseSucceeded, nil); err != nil {
		return err
	}
	pruneCompletedUpdates(manifest, logger)
	return nil
}

func waitForProcessExit(ctx context.Context, pid int, options UpdaterOptions, logger *slog.Logger) error {
	alive := options.ProcessAlive
	if alive == nil {
		alive = processRunning
	}
	logger.InfoContext(ctx, "updater_waiting_for_process_exit", "pid", pid)
	return pollUntil(ctx, defaultWaitInterval, func() (bool, error) { return !alive(pid), nil })
}

func waitForReady(ctx context.Context, path string, m applyManifest, options UpdaterOptions) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(options.ReadyTimeout, readyTimeout))
	defer cancel()
	err := pollUntil(ctx, 100*time.Millisecond, func() (bool, error) {
		var id string
		if err := readJSONFile(path+".ready", &id); err == nil {
			return id == m.ID, nil
		} else if errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else {
			return false, err
		}
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.New("new version did not confirm readiness; program and backup retained; see " + m.LogPath)
	}
	return err
}

func pollUntil(ctx context.Context, interval time.Duration, check func() (bool, error)) error {
	for {
		if done, err := check(); err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func updaterLogger(logPath string, extra io.Writer) (*slog.Logger, func(), error) {
	writers, closeLog := []io.Writer{}, func() {}
	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			return nil, closeLog, err
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, closeLog, err
		}
		writers, closeLog = append(writers, f), func() { _ = f.Close() }
	}
	if extra != nil {
		writers = append(writers, extra)
	}
	if len(writers) == 0 {
		writers = append(writers, os.Stdout)
	}
	return slog.New(slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{AddSource: true, Level: slog.LevelInfo})).With("component", "denova-updater"), closeLog, nil
}

func applyStagedUpdate(ctx context.Context, manifest applyManifest, logger *slog.Logger) error {
	if err := validateApplyManifest(manifest); err != nil {
		return err
	}
	for _, entry := range updateEntries(manifest) {
		if entry.Optional {
			if _, err := os.Stat(entry.Source); os.IsNotExist(err) {
				continue
			}
		}
		logger.InfoContext(ctx, "updater_replacing_entry", "target", entry.Target, "source", entry.Source)
		if err := copyEntry(entry); err != nil {
			return err
		}
	}
	return nil
}

func validateApplyManifest(m applyManifest) error {
	if m.SourceDir == "" || m.InstallDir == "" || m.BackupDir == "" || m.TargetExecutable == "" || m.UpdaterExecutable == "" {
		return fmt.Errorf("update manifest fields are incomplete")
	}
	return validateReleasePackage(m.SourceDir, filepath.Base(m.TargetExecutable), filepath.Base(m.UpdaterExecutable))
}

func updateEntries(m applyManifest) []replaceEntry {
	mk := func(name string, dir, opt bool) replaceEntry {
		return replaceEntry{Source: filepath.Join(m.SourceDir, name), Target: filepath.Join(m.InstallDir, name), Backup: filepath.Join(m.BackupDir, name), Dir: dir, Optional: opt}
	}
	return []replaceEntry{
		mk(filepath.Base(m.TargetExecutable), false, false), mk(filepath.Base(m.UpdaterExecutable), false, false),
		mk("skills", true, false), mk("tools", true, false), mk("licenses", true, false),
		mk("README.md", false, true), mk("README.en.md", false, true), mk("CHANGELOG.md", false, true), mk("LICENSE", false, true),
	}
}

func backupUpdate(m *applyManifest) error {
	m.OriginalEntries = nil
	for _, entry := range updateEntries(*m) {
		info, err := os.Stat(entry.Target)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := copyEntry(replaceEntry{Source: entry.Target, Target: entry.Backup, Dir: info.IsDir()}); err != nil {
			return err
		}
		m.OriginalEntries = append(m.OriginalEntries, filepath.Base(entry.Target))
	}
	return nil
}

func copyEntry(entry replaceEntry) error {
	if entry.Dir {
		if err := os.RemoveAll(entry.Target); err != nil {
			return err
		}
		if err := copyDir(entry.Source, entry.Target); err != nil {
			return fmt.Errorf("replace update directory target=%s err=%w", entry.Target, err)
		}
		return nil
	}
	info, err := os.Stat(entry.Source)
	if err != nil {
		if entry.Optional && os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("update package is missing file %s: %w", filepath.Base(entry.Source), err)
	}
	if info.IsDir() {
		return fmt.Errorf("update package file is a directory: %s", entry.Source)
	}
	if err := copyFile(entry.Source, entry.Target, info.Mode().Perm()); err != nil {
		return fmt.Errorf("replace update file target=%s err=%w", entry.Target, err)
	}
	return nil
}

func rollbackUpdate(ctx context.Context, m applyManifest, logger *slog.Logger) error {
	entries := updateEntries(m)
	for _, entry := range append(entries[1:], entries[0]) {
		logger.InfoContext(ctx, "updater_rolling_back_entry", "target", entry.Target)
		if !slices.Contains(m.OriginalEntries, filepath.Base(entry.Target)) {
			if err := os.RemoveAll(entry.Target); err != nil {
				return err
			}
			continue
		}
		entry.Source, entry.Optional = entry.Backup, false
		if err := copyEntry(entry); err != nil {
			return err
		}
	}
	return nil
}

func startRelaunch(ctx context.Context, manifestPath string, m applyManifest, options UpdaterOptions, logger *slog.Logger) error {
	start := options.StartProcess
	if start == nil {
		start = func(executable string, args, env []string) error {
			cmd := exec.Command(executable, args[min(1, len(args)):]...)
			cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stdout, os.Stderr
			return cmd.Start()
		}
	}
	args := m.RelaunchArgs
	if len(args) == 0 {
		args = []string{m.TargetExecutable, "--no-open"}
	}
	logger.InfoContext(ctx, "updater_starting_denova", "executable", m.TargetExecutable, "args", len(args))
	env := slices.DeleteFunc(os.Environ(), func(item string) bool {
		key, _, _ := strings.Cut(item, "=")
		return strings.EqualFold(key, "DENOVA_UPDATE_MANIFEST") || strings.EqualFold(key, "DENOVA_UPDATE_ID") || strings.EqualFold(key, "DENOVA_UPDATE_FROM_VERSION")
	})
	if m.State == phaseStarting {
		env = append(env, "DENOVA_UPDATE_MANIFEST="+manifestPath, "DENOVA_UPDATE_ID="+m.ID, "DENOVA_UPDATE_FROM_VERSION="+m.PreviousVersion)
	}
	return start(m.TargetExecutable, args, env)
}

func pruneCompletedUpdates(m applyManifest, logger *slog.Logger) {
	root := updateDataDir(m.InstallDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		logger.Warn("update_cleanup_failed", "error", err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || (entry.Name() != "downloads" && !strings.HasPrefix(entry.Name(), "pending-")) {
			continue
		}
		if p := filepath.Join(root, entry.Name()); filepath.Clean(p) != filepath.Dir(m.SourceDir) {
			if err := os.RemoveAll(p); err != nil {
				logger.Warn("update_cleanup_failed", "path", p, "error", err)
			}
		}
	}
}

func updaterExecutableName() string {
	if runtime.GOOS == "windows" {
		return "denova-updater.exe"
	}
	return "denova-updater"
}

func relaunchArgs(args []string, executable string) []string {
	next := []string{executable}
	for _, arg := range args[min(1, len(args)):] {
		if arg == "--no-open" || arg == "-no-open" || strings.HasPrefix(arg, "--no-open=") || strings.HasPrefix(arg, "-no-open=") {
			continue
		}
		next = append(next, arg)
	}
	return append(next, "--no-open")
}

func updateDataDir(installDir string) string { return filepath.Join(installDir, updateDataDirName) }

func setPhase(path string, m *applyManifest, phase Phase, cause error) error {
	m.State, m.Error = phase, ""
	if cause != nil {
		m.Error = cause.Error()
	}
	slog.Info("update_state_changed", "id", m.ID, "version", m.Version, "phase", phase, "error", m.Error)
	return writeManifest(path, *m)
}

func writeManifest(path string, m applyManifest) error {
	m.ExecutableName = filepath.Base(m.TargetExecutable)
	if len(m.RelaunchArgs) > 0 {
		m.RelaunchArgs = append([]string{m.ExecutableName}, m.RelaunchArgs[1:]...)
	}
	if err := writeJSONFile(path, m, 0o644); err != nil {
		return fmt.Errorf("write update manifest: %w", err)
	}
	return nil
}

func readManifest(path string) (applyManifest, error) {
	var m applyManifest
	if err := readJSONFile(path, &m); err != nil {
		return applyManifest{}, fmt.Errorf("read update manifest: %w", err)
	}
	m.ID = cmp.Or(m.ID, rand.Text())
	if _, err := checkPhaseState(m.State); err != nil || m.State == "idle" {
		return applyManifest{}, fmt.Errorf("unsupported update state %q", m.State)
	}
	if !filepath.IsLocal(m.ExecutableName) || filepath.Base(m.ExecutableName) != m.ExecutableName || m.ExecutableName == "." {
		return applyManifest{}, fmt.Errorf("invalid update executable name %q", m.ExecutableName)
	}
	root := filepath.Dir(path)
	if filepath.Base(filepath.Dir(root)) != updateDataDirName || !strings.HasPrefix(filepath.Base(root), "pending-") {
		return applyManifest{}, fmt.Errorf("manifest is outside an update transaction: %s", path)
	}
	m.InstallDir = filepath.Dir(filepath.Dir(root))
	m.SourceDir, m.BackupDir, m.LogPath = filepath.Join(root, releasePackageRootName), filepath.Join(root, "backup"), filepath.Join(root, applyLogFileName)
	m.TargetExecutable, m.UpdaterExecutable = filepath.Join(m.InstallDir, m.ExecutableName), filepath.Join(m.SourceDir, updaterExecutableName())
	if len(m.RelaunchArgs) > 0 {
		m.RelaunchArgs[0] = m.TargetExecutable
	}
	return m, nil
}

func writePendingManifestRef(updateDir, manifestPath string) error {
	rel, err := filepath.Rel(updateDir, manifestPath)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("manifest is outside update directory: %s", manifestPath)
	}
	if err := writeJSONFile(filepath.Join(updateDir, pendingManifestRefName), pendingManifestRef{ManifestPath: filepath.ToSlash(rel)}, 0o644); err != nil {
		return fmt.Errorf("record pending update: %w", err)
	}
	return nil
}

func readPendingManifestRef(updateDir string) (string, error) {
	var ref pendingManifestRef
	if err := readJSONFile(filepath.Join(updateDir, pendingManifestRefName), &ref); err != nil {
		return "", fmt.Errorf("read pending update: %w", err)
	}
	if dir := filepath.Dir(ref.ManifestPath); !filepath.IsLocal(ref.ManifestPath) || filepath.Base(ref.ManifestPath) != manifestFileName || !strings.HasPrefix(dir, "pending-") || filepath.Base(dir) != dir {
		return "", fmt.Errorf("invalid pending update reference %q", ref.ManifestPath)
	}
	return filepath.Join(updateDir, ref.ManifestPath), nil
}

func writeFileAtomic(target string, mode os.FileMode, write func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".update-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if err := write(out); err != nil {
		return err
	}
	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return err
	}
	if err := renameUpdatePath(out.Name(), target); err != nil {
		return err
	}
	return localfs.SyncDirectory(filepath.Dir(target))
}

func writeJSONFile(path string, value any, mode os.FileMode) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, mode, func(out *os.File) error { _, err := out.Write(append(data, '\n')); return err })
}

func readJSONFile(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func copyFile(source, target string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFileAtomic(target, mode, func(out *os.File) error { _, err := io.Copy(out, in); return err })
}

func copyDir(source, target string) error {
	return filepath.WalkDir(source, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, p)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported update entry: %s", p)
		}
		return copyFile(p, dest, info.Mode().Perm())
	})
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
