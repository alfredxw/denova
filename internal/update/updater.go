package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/internal/buildinfo"
)

const (
	defaultWaitInterval = 500 * time.Millisecond
	applyRestartDelay   = 500 * time.Millisecond
	applyHandoffTimeout = 5 * time.Second
	readyTimeout        = 90 * time.Second
)

type ApplyInvocation struct {
	Executable string
	Args       []string
	Env        []string
}

type ApplyScheduler struct {
	Shutdown     func()
	Delay        time.Duration
	ManifestPath string
	Manifest     ApplyManifest
	Start        func(ApplyInvocation) error
	Exit         func(int)
	Sleep        func(time.Duration)
	Logger       *slog.Logger
}

type UpdaterOptions struct {
	ProcessAlive func(int) bool
	StartProcess func(string, []string, []string) error
	LogOutput    io.Writer
	ReadyTimeout time.Duration
}

type replaceEntry struct {
	Source, Target, Backup string
	Dir, Optional          bool
}

func (s ApplyScheduler) Schedule(ctx context.Context) error {
	if s.Manifest.UpdaterExecutable == "" {
		return fmt.Errorf("update manifest is missing updater_executable")
	}
	if _, err := os.Stat(s.Manifest.UpdaterExecutable); err != nil {
		return fmt.Errorf("start updater: %w", err)
	}
	if s.ManifestPath == "" {
		return fmt.Errorf("update manifest path is required")
	}
	if _, err := os.Stat(s.ManifestPath); err != nil {
		return fmt.Errorf("update manifest is missing: %w", err)
	}
	delay := s.Delay
	if delay <= 0 {
		delay = applyRestartDelay
	}
	start, exit, sleep, logger := s.Start, s.Exit, s.Sleep, s.Logger
	if start == nil {
		start = startApplyProcess
	}
	if exit == nil {
		exit = os.Exit
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = slog.Default()
	}
	invocation := ApplyInvocation{
		Executable: s.Manifest.UpdaterExecutable,
		Args:       []string{s.Manifest.UpdaterExecutable, "--manifest", s.ManifestPath},
		Env:        append([]string(nil), os.Environ()...),
	}
	if err := start(invocation); err != nil {
		return err
	}
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.ErrorContext(ctx, "updater_schedule_panic_recovered", "error", recovered)
			}
		}()
		logger.InfoContext(ctx, "updater_scheduled", "executable", invocation.Executable, "manifest", s.ManifestPath, "delay", delay)
		sleep(delay)
		if s.Shutdown != nil {
			s.Shutdown()
		}
		exit(0)
	}()
	return nil
}

func (s *Service) Apply(ctx context.Context, shutdown func(), port int, expectedID string) (ApplyResult, error) {
	if buildinfo.Distribution == "desktop" {
		return ApplyResult{}, errors.New("desktop updates are managed by the desktop application")
	}
	if !updateOperation.TryLock() {
		return ApplyResult{}, ErrUpdateBusy
	}
	defer updateOperation.Unlock()
	unlock, err := s.lockOperation()
	if err != nil {
		return ApplyResult{}, err
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	if s.executablePath == "" {
		return ApplyResult{}, fmt.Errorf("cannot locate the current executable")
	}
	installDir := filepath.Dir(s.executablePath)
	manifestPath, err := readPendingManifestRef(updateDataDir(installDir))
	if err != nil {
		return ApplyResult{}, err
	}
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return ApplyResult{}, err
	}
	if manifest.State != PhaseStaged || manifest.ID != expectedID {
		return ApplyResult{}, fmt.Errorf("no staged update to apply")
	}
	manifest.CurrentPID = os.Getpid()
	manifest.RelaunchArgs = relaunchArgs(os.Args, s.executablePath)
	if port > 0 {
		manifest.RelaunchArgs = append(manifest.RelaunchArgs, "--port", fmt.Sprint(port))
	}
	if err := setPhase(manifestPath, &manifest, PhaseWaiting, nil); err != nil {
		return ApplyResult{}, err
	}
	unlock()
	locked = false
	if err := (ApplyScheduler{ManifestPath: manifestPath, Manifest: manifest, Shutdown: shutdown}).Schedule(ctx); err != nil {
		unlock, lockErr := lockInstallation(installDir)
		if lockErr != nil {
			return ApplyResult{}, errors.Join(err, lockErr)
		}
		defer unlock()
		return ApplyResult{}, errors.Join(err, setPhase(manifestPath, &manifest, PhaseStaged, err))
	}
	return ApplyResult{Status: "restarting", ID: manifest.ID, Version: manifest.Version, LogPath: manifest.LogPath}, nil
}

func startApplyProcess(invocation ApplyInvocation) error {
	args := invocation.Args[min(1, len(invocation.Args)):]
	manifestPath := invocation.Args[len(invocation.Args)-1]
	if err := os.Remove(manifestPath + ".accepted"); err != nil && !os.IsNotExist(err) {
		return err
	}
	manifest, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(invocation.Executable, args...)
	cmd.Env = invocation.Env
	output, err := os.OpenFile(manifest.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open updater output log %s: %w", manifest.LogPath, err)
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		return err
	}
	accepted := false
	defer func() {
		if !accepted {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		} else {
			_ = cmd.Process.Release()
		}
	}()
	deadline := time.Now().Add(applyHandoffTimeout)
	for time.Now().Before(deadline) {
		var id string
		if err := readJSONFile(manifestPath+".accepted", &id); err == nil && id == manifest.ID {
			accepted = true
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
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
	if err != nil {
		return false, err
	}
	if (m.State == PhaseStarting && os.Getenv("DENOVA_UPDATE_ID") == m.ID && os.Getenv("DENOVA_UPDATE_MANIFEST") == path) || m.State == PhaseStaged || m.State == PhaseSucceeded || m.State == PhaseFailed {
		return false, nil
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
	case PhaseStaged, PhaseSucceeded, PhaseFailed:
		unlock()
		return false, nil
	case PhaseStarting:
		var readyID string
		if readJSONFile(path+".ready", &readyID) == nil && readyID == m.ID {
			err = setPhase(path, &m, PhaseSucceeded, nil)
		} else {
			err = setPhase(path, &m, PhaseFailed, fmt.Errorf("update startup was interrupted; inspect %s", m.LogPath))
		}
		unlock()
		return false, err
	case PhaseWaiting, PhaseBackingUp:
		err = setPhase(path, &m, PhaseFailed, fmt.Errorf("update interrupted in phase %s; inspect %s", m.State, m.LogPath))
		unlock()
		return false, err
	case PhaseApplying, PhaseRollingBack:
		m.CurrentPID = os.Getpid()
		err = writeManifest(path, m)
		unlock()
		if err != nil {
			return false, err
		}
		err = startApplyProcess(ApplyInvocation{Executable: m.UpdaterExecutable, Args: []string{m.UpdaterExecutable, "--manifest", path}, Env: os.Environ()})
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
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/update/status", nil)
		if err != nil {
			return err
		}
		if resp, err := client.Do(req); err == nil {
			var status Status
			decodeErr := json.NewDecoder(resp.Body).Decode(&status)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && decodeErr == nil && status.ID == id && status.Phase == PhaseStarting && sameVersion(status.CurrentVersion, version) && sameVersion(status.Version, version) {
				return writeJSONFile(path+".ready", id, 0o600)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("confirm update readiness: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func waitForReady(ctx context.Context, path string, m ApplyManifest, options UpdaterOptions) error {
	timeout := options.ReadyTimeout
	if timeout <= 0 {
		timeout = readyTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		var id string
		if err := readJSONFile(path+".ready", &id); err == nil && id == m.ID {
			return nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.New("new version did not confirm readiness; program and backup retained; see " + m.LogPath)
		case <-time.After(100 * time.Millisecond):
		}
	}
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
	switch manifest.State {
	case PhaseStaged, PhaseWaiting:
		if err := validateApplyManifest(manifest); err != nil {
			_ = setPhase(manifestPath, &manifest, PhaseFailed, err)
			return err
		}
		if err := setPhase(manifestPath, &manifest, PhaseWaiting, nil); err != nil {
			return err
		}
	case PhaseApplying, PhaseRollingBack:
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
		if manifest.State == PhaseWaiting {
			_ = setPhase(manifestPath, &manifest, PhaseFailed, err)
		}
		return err
	}
	restore := func(cause error) error {
		if err := setPhase(manifestPath, &manifest, PhaseRollingBack, cause); err != nil {
			return errors.Join(cause, err)
		}
		if err := rollbackUpdate(ctx, manifest, logger); err != nil {
			return errors.Join(cause, err)
		}
		if err := setPhase(manifestPath, &manifest, PhaseFailed, cause); err != nil {
			return errors.Join(cause, err)
		}
		return errors.Join(cause, startRelaunch(ctx, manifestPath, manifest, options, logger))
	}
	if manifest.State == PhaseApplying || manifest.State == PhaseRollingBack {
		return restore(fmt.Errorf("recovered an interrupted update; previous program files restored"))
	}
	if err := setPhase(manifestPath, &manifest, PhaseBackingUp, nil); err != nil {
		return err
	}
	if err := backupUpdate(&manifest); err != nil {
		_ = setPhase(manifestPath, &manifest, PhaseFailed, err)
		return errors.Join(err, startRelaunch(ctx, manifestPath, manifest, options, logger))
	}
	if err := setPhase(manifestPath, &manifest, PhaseApplying, nil); err != nil {
		return err
	}
	if err := applyStagedUpdate(ctx, manifest, logger); err != nil {
		return restore(err)
	}
	if err := setPhase(manifestPath, &manifest, PhaseStarting, nil); err != nil {
		return restore(err)
	}
	if err := startRelaunch(ctx, manifestPath, manifest, options, logger); err != nil {
		return restore(err)
	}
	if err := waitForReady(ctx, manifestPath, manifest, options); err != nil {
		_ = setPhase(manifestPath, &manifest, PhaseFailed, err)
		return err
	}
	if err := setPhase(manifestPath, &manifest, PhaseSucceeded, nil); err != nil {
		return err
	}
	pruneCompletedUpdates(manifest, logger)
	return nil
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
		writers = append(writers, f)
		closeLog = func() { _ = f.Close() }
	}
	if extra != nil {
		writers = append(writers, extra)
	}
	if len(writers) == 0 {
		writers = append(writers, os.Stdout)
	}
	return slog.New(slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{AddSource: true, Level: slog.LevelInfo})).With("component", "denova-updater"), closeLog, nil
}

func waitForProcessExit(ctx context.Context, pid int, options UpdaterOptions, logger *slog.Logger) error {
	alive := options.ProcessAlive
	if alive == nil {
		alive = processRunning
	}
	logger.InfoContext(ctx, "updater_waiting_for_process_exit", "pid", pid)
	for alive(pid) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(defaultWaitInterval):
		}
	}
	return nil
}

func applyStagedUpdate(ctx context.Context, manifest ApplyManifest, logger *slog.Logger) error {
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

func validateApplyManifest(m ApplyManifest) error {
	if m.SourceDir == "" || m.InstallDir == "" || m.BackupDir == "" || m.TargetExecutable == "" || m.UpdaterExecutable == "" {
		return fmt.Errorf("update manifest fields are incomplete")
	}
	return validateReleasePackage(m.SourceDir, filepath.Base(m.TargetExecutable), filepath.Base(m.UpdaterExecutable))
}

func updateEntries(m ApplyManifest) []replaceEntry {
	entry := func(target, name string, dir, optional bool) replaceEntry {
		return replaceEntry{Source: filepath.Join(m.SourceDir, name), Target: target, Backup: filepath.Join(m.BackupDir, name), Dir: dir, Optional: optional}
	}
	return []replaceEntry{
		entry(m.TargetExecutable, filepath.Base(m.TargetExecutable), false, false),
		entry(installUpdaterTarget(m.InstallDir, m.UpdaterExecutable), filepath.Base(m.UpdaterExecutable), false, false),
		entry(filepath.Join(m.InstallDir, "skills"), "skills", true, false),
		entry(filepath.Join(m.InstallDir, "tools"), "tools", true, false),
		entry(filepath.Join(m.InstallDir, "licenses"), "licenses", true, false),
		entry(filepath.Join(m.InstallDir, "README.md"), "README.md", false, true),
		entry(filepath.Join(m.InstallDir, "README.en.md"), "README.en.md", false, true),
		entry(filepath.Join(m.InstallDir, "CHANGELOG.md"), "CHANGELOG.md", false, true),
		entry(filepath.Join(m.InstallDir, "LICENSE"), "LICENSE", false, true),
	}
}

func backupUpdate(m *ApplyManifest) error {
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

func rollbackUpdate(ctx context.Context, m ApplyManifest, logger *slog.Logger) error {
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

func startRelaunch(ctx context.Context, manifestPath string, m ApplyManifest, options UpdaterOptions, logger *slog.Logger) error {
	start := options.StartProcess
	if start == nil {
		start = startProcess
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
	if m.State == PhaseStarting {
		env = append(env, "DENOVA_UPDATE_MANIFEST="+manifestPath, "DENOVA_UPDATE_ID="+m.ID, "DENOVA_UPDATE_FROM_VERSION="+m.PreviousVersion)
	}
	return start(m.TargetExecutable, args, env)
}

func startProcess(executable string, args, env []string) error {
	cmd := exec.Command(executable, args[min(1, len(args)):]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stdout, os.Stderr
	return cmd.Start()
}
