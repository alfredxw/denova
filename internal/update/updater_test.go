package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"denova/internal/hostruntime"
)

func TestApplySchedulerAndBrokenOutputHandoff(t *testing.T) {
	dir := t.TempDir()
	updater, manifest := filepath.Join(dir, updaterExecutableName()), filepath.Join(dir, manifestFileName)
	_ = os.WriteFile(updater, []byte("u"), 0o755)
	_ = os.WriteFile(manifest, []byte("{}"), 0o644)
	started, cleaned, exited := make(chan ApplyInvocation, 1), make(chan struct{}), make(chan int, 1)
	sched := ApplyScheduler{
		Delay: 10 * time.Millisecond, ManifestPath: manifest, Manifest: ApplyManifest{UpdaterExecutable: updater},
		Sleep:    func(d time.Duration) {},
		Start:    func(inv ApplyInvocation) error { inv.Env = nil; started <- inv; return nil },
		Shutdown: func() { close(cleaned) },
		Exit: func(code int) {
			select {
			case <-cleaned:
			default:
				t.Error("exit before shutdown")
			}
			exited <- code
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := sched.Schedule(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := <-started; !reflect.DeepEqual(got, ApplyInvocation{Executable: updater, Args: []string{updater, "--manifest", manifest}}) || <-exited != 0 {
		t.Fatalf("unexpected scheduler invocation: %#v", got)
	}
	fail := errors.New("handoff failed")
	if err := (ApplyScheduler{ManifestPath: manifest, Manifest: ApplyManifest{UpdaterExecutable: updater}, Start: func(ApplyInvocation) error { return fail }, Exit: func(int) { t.Error("exited on failure") }}).Schedule(context.Background()); !errors.Is(err, fail) {
		t.Fatalf("expected handoff failure, got %v", err)
	}

	// Detached parent with broken stdout/stderr still completes handoff via transaction log.
	install := t.TempDir()
	source := filepath.Join(updateDataDir(install), "pending-test", releasePackageRootName)
	writeUpdateTestPackage(t, source, updateTestPackageContents{Executable: "new", Updater: "new", Skill: "new", Ripgrep: "new", License: "new"})
	mp := filepath.Join(filepath.Dir(source), manifestFileName)
	_ = writeManifest(mp, ApplyManifest{ID: "handoff-out", State: PhaseWaiting, Version: "0.2.0", SourceDir: source, InstallDir: install, BackupDir: filepath.Join(filepath.Dir(source), "backup"), TargetExecutable: filepath.Join(install, "nova"), UpdaterExecutable: filepath.Join(source, updaterExecutableName())})
	exe, _ := os.Executable()
	r, w, _ := os.Pipe()
	_ = r.Close()
	defer w.Close()
	cmd := exec.Command(exe, "-test.run=^TestApplyProcessBrokenOutputParent$", "--", mp)
	cmd.Env = append(os.Environ(), "DENOVA_TEST_APPLY_PARENT=1")
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		t.Fatalf("broken pipe handoff: %v", err)
	}
	if logData, _ := os.ReadFile(filepath.Join(filepath.Dir(source), applyLogFileName)); !strings.Contains(string(logData), "helper updater output") {
		t.Fatalf("log missing helper output: %q", logData)
	}
	// Unavailable output log must reject launch.
	m, _ := readManifest(mp)
	_ = os.Remove(m.LogPath)
	_ = os.Remove(mp + ".accepted")
	_ = os.Mkdir(m.LogPath, 0o700)
	if err := startApplyProcess(ApplyInvocation{Executable: exe, Args: []string{exe, "-test.run=^TestApplyProcessHelper$", "--", mp}, Env: append(os.Environ(), "DENOVA_TEST_APPLY_HELPER=1")}); err == nil || !strings.Contains(err.Error(), "open updater output log") {
		t.Fatalf("unavailable log accepted: %v", err)
	}
}

func TestApplyProcessHelper(t *testing.T) {
	if os.Getenv("DENOVA_TEST_APPLY_HELPER") != "1" {
		t.Skip("helper process only")
	}
	path := os.Args[len(os.Args)-1]
	m, err := readManifest(path)
	if err != nil {
		os.Exit(3)
	}
	fmt.Fprintln(os.Stderr, "helper updater output")
	if writeJSONFile(path+".accepted", m.ID, 0o600) != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func TestApplyProcessBrokenOutputParent(t *testing.T) {
	if os.Getenv("DENOVA_TEST_APPLY_PARENT") != "1" {
		t.Skip("helper process only")
	}
	exe, _ := os.Executable()
	path := os.Args[len(os.Args)-1]
	if startApplyProcess(ApplyInvocation{Executable: exe, Args: []string{exe, "-test.run=^TestApplyProcessHelper$", "--", path}, Env: append(os.Environ(), "DENOVA_TEST_APPLY_HELPER=1")}) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestRunUpdaterApplyRollbackRecoveryAndLegacy(t *testing.T) {
	// 1. Happy path apply + backup + relaunch.
	install := t.TempDir()
	source := filepath.Join(updateDataDir(install), "pending-test", "denova")
	backup := filepath.Join(filepath.Dir(source), "backup")
	target := filepath.Join(install, "nova")
	writeUpdateTestPackage(t, install, updateTestPackageContents{Executable: "old", Updater: "old-u", Web: "old-w", Skill: "old-s", Ripgrep: "old-rg", License: "old"})
	writeUpdateTestPackage(t, source, updateTestPackageContents{Executable: "new", Updater: "new-u", Web: "new-w", Skill: "new-s", Ripgrep: "new-rg", License: "new"})
	mp := filepath.Join(filepath.Dir(source), manifestFileName)
	_ = writeManifest(mp, ApplyManifest{SourceDir: source, InstallDir: install, BackupDir: backup, CurrentPID: 12345, TargetExecutable: target, UpdaterExecutable: filepath.Join(source, updaterExecutableName()), RelaunchArgs: []string{target, "--port", "8080", "--no-open"}, Version: "0.2.0"})
	var launched string
	if err := RunUpdater(context.Background(), mp, UpdaterOptions{
		ProcessAlive: func(int) bool { return false },
		StartProcess: func(exe string, args, env []string) error {
			launched = exe
			return acknowledgeTestLaunch(exe, args, env)
		},
	}); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, target, "new")
	assertFileContent(t, filepath.Join(install, "web", "index.html"), "old-w")
	assertFileContent(t, filepath.Join(install, "skills", "demo", "SKILL.md"), "new-s")
	assertFileContent(t, filepath.Join(backup, "nova"), "old")
	if launched != target {
		t.Fatalf("launched = %q", launched)
	}

	// 2. Launch failure rolls back files; readiness failure keeps new program.
	install2 := t.TempDir()
	source2 := filepath.Join(updateDataDir(install2), "pending-test", "denova")
	writeUpdateTestPackage(t, install2, updateTestPackageContents{Executable: "old", Updater: "old", Skill: "old", Ripgrep: "old", License: "old"})
	writeUpdateTestPackage(t, source2, updateTestPackageContents{Executable: "new", Updater: "new", Skill: "new", Ripgrep: "new", License: "new"})
	mp2 := filepath.Join(filepath.Dir(source2), manifestFileName)
	_ = writeManifest(mp2, ApplyManifest{ID: "rb", State: PhaseStaged, Version: "0.2.0", InstallDir: install2, SourceDir: source2, BackupDir: filepath.Join(filepath.Dir(source2), "backup"), TargetExecutable: filepath.Join(install2, "nova"), UpdaterExecutable: filepath.Join(source2, updaterExecutableName())})
	launchErr := errors.New("launch failed")
	if err := RunUpdater(context.Background(), mp2, UpdaterOptions{ProcessAlive: func(int) bool { return false }, StartProcess: func(string, []string, []string) error { return launchErr }}); !errors.Is(err, launchErr) {
		t.Fatalf("expected launchErr, got %v", err)
	}
	assertFileContent(t, filepath.Join(install2, "nova"), "old")

	// Readiness failure keeps new program & marks PhaseFailed.
	_ = writeManifest(mp2, ApplyManifest{ID: "ready-fail", State: PhaseStaged, Version: "0.2.0", InstallDir: install2, SourceDir: source2, BackupDir: filepath.Join(filepath.Dir(source2), "backup"), TargetExecutable: filepath.Join(install2, "nova"), UpdaterExecutable: filepath.Join(source2, updaterExecutableName())})
	if err := RunUpdater(context.Background(), mp2, UpdaterOptions{ProcessAlive: func(int) bool { return false }, ReadyTimeout: 20 * time.Millisecond, StartProcess: func(string, []string, []string) error { return writeJSONFile(mp2+".ready", "wrong", 0o600) }}); err == nil {
		t.Fatal("accepted wrong ready id")
	}
	assertFileContent(t, filepath.Join(install2, "nova"), "new")
	if m, _ := readManifest(mp2); m.State != PhaseFailed || m.Error == "" {
		t.Fatalf("expected PhaseFailed: %+v", m)
	}

	// 3. Repeatable recovery for interrupted PhaseApplying / PhaseRollingBack preserves user .denova.
	for _, phase := range []Phase{PhaseApplying, PhaseRollingBack} {
		inst := t.TempDir()
		src := filepath.Join(updateDataDir(inst), "pending-test", "denova")
		writeUpdateTestPackage(t, inst, updateTestPackageContents{Executable: "old", Updater: "old", Web: "old-w", Skill: "old", Ripgrep: "old", License: "old"})
		writeUpdateTestPackage(t, src, updateTestPackageContents{Executable: "new"})
		m := ApplyManifest{ID: "rec", State: phase, Version: "0.2.0", InstallDir: inst, SourceDir: src, BackupDir: filepath.Join(filepath.Dir(src), "backup"), TargetExecutable: filepath.Join(inst, "nova"), UpdaterExecutable: filepath.Join(src, updaterExecutableName())}
		_ = backupUpdate(&m)
		_ = os.WriteFile(m.TargetExecutable, []byte("new"), 0o755)
		_ = os.RemoveAll(filepath.Join(inst, "skills"))
		_ = os.WriteFile(filepath.Join(inst, "README.md"), []byte("new-only"), 0o600)
		_ = os.MkdirAll(filepath.Join(inst, ".denova"), 0o755)
		_ = os.WriteFile(filepath.Join(inst, ".denova", "data"), []byte("safe"), 0o600)
		p := filepath.Join(filepath.Dir(src), manifestFileName)
		_ = writeManifest(p, m)
		if err := RunUpdater(context.Background(), p, UpdaterOptions{ProcessAlive: func(int) bool { return false }, StartProcess: func(string, []string, []string) error { return nil }, LogOutput: io.Discard}); err == nil {
			t.Fatal("recovery must return error")
		}
		if err := rollbackUpdate(context.Background(), m, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatal(err)
		}
		assertFileContent(t, m.TargetExecutable, "old")
		assertFileContent(t, filepath.Join(inst, ".denova", "data"), "safe")
		if _, err := os.Stat(filepath.Join(inst, "README.md")); !os.IsNotExist(err) {
			t.Fatal("new-only file survived rollback")
		}
	}

	// 4. v0.5.1 legacy manifest upgrade.
	instL := t.TempDir()
	rootL := filepath.Join(updateDataDir(instL), "pending-0.2.0")
	srcL := filepath.Join(rootL, releasePackageRootName)
	writeUpdateTestPackage(t, instL, updateTestPackageContents{Executable: "old"})
	writeUpdateTestPackage(t, srcL, updateTestPackageContents{Executable: "new"})
	pL, tgtL := filepath.Join(rootL, manifestFileName), filepath.Join(instL, "nova")
	_ = writeJSONFile(pL, map[string]any{"source_dir": srcL, "install_dir": instL, "backup_dir": filepath.Join(updateDataDir(instL), "backup-legacy"), "target_executable": tgtL, "updater_executable": filepath.Join(srcL, updaterExecutableName()), "relaunch_args": []string{tgtL, "--no-open"}, "version": "0.2.0"}, 0o600)
	_ = writeJSONFile(filepath.Join(updateDataDir(instL), pendingManifestRefName), pendingManifestRef{ManifestPath: pL}, 0o600)
	if err := RunUpdater(context.Background(), pL, UpdaterOptions{
		ProcessAlive: func(int) bool { return false },
		StartProcess: func(exe string, args, env []string) error {
			if !slices.Contains(env, "DENOVA_UPDATE_FROM_VERSION=0.5.1") {
				t.Fatal("missing legacy origin")
			}
			return acknowledgeTestLaunch(exe, args, env)
		},
	}); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, tgtL, "new")
	if m, _ := readManifest(pL); m.State != PhaseSucceeded || m.PreviousVersion != "0.5.1" {
		t.Fatalf("legacy manifest: %+v", m)
	}
}

func TestHandoffRetryOriginLockReadinessAndSlowShutdown(t *testing.T) {
	// Slow shutdown synctest.
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if err := waitForProcessExit(context.Background(), 123, UpdaterOptions{ProcessAlive: func(int) bool { return time.Since(started) < 90*time.Second }}, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil || time.Since(started) < 90*time.Second {
			t.Fatalf("abandoned slow shutdown: %v", err)
		}
	})

	// Relaunch scopes update origin env to PhaseStarting only.
	t.Setenv("DENOVA_UPDATE_FROM_VERSION", "0.5.1")
	for _, tc := range []struct {
		state  Phase
		origin string
	}{{PhaseStarting, "0.6.0"}, {PhaseFailed, ""}} {
		_ = startRelaunch(context.Background(), "m", ApplyManifest{ID: "x", State: tc.state, PreviousVersion: "0.6.0", TargetExecutable: "denova", RelaunchArgs: []string{"denova", "--no-open"}}, UpdaterOptions{
			StartProcess: func(_ string, _ []string, env []string) error {
				has := slices.Contains(env, "DENOVA_UPDATE_FROM_VERSION=0.6.0")
				if (tc.origin != "") != has {
					t.Fatalf("state=%s origin mismatch", tc.state)
				}
				return nil
			},
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}

	// Failed Apply handoff stays PhaseStaged & retryable.
	inst, src := t.TempDir(), t.TempDir()
	writeUpdateTestPackage(t, inst, updateTestPackageContents{Executable: "old"})
	writeUpdateTestPackage(t, src, updateTestPackageContents{Executable: "new", Updater: "not-a-binary"})
	svc := &Service{currentVersion: "0.1.0", executablePath: filepath.Join(inst, "nova")}
	_, _ = svc.stageUpdate(src, "0.2.0")
	st, _ := svc.Status()
	for range 2 {
		if _, err := svc.Apply(context.Background(), func() { t.Error("unexpected shutdown") }, 0, st.ID); err == nil {
			t.Fatal("expected handoff failure")
		}
		if after, _ := svc.Status(); after.Phase != PhaseStaged || after.Error == "" {
			t.Fatalf("retryable status lost: %+v", after)
		}
	}

	// Installation lock rejects concurrent service; Status uses relative log path.
	unlock, err := lockInstallation(inst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lockOperation(); !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("expected busy: %v", err)
	}
	unlock()
	if !strings.HasPrefix(st.LogPath, ".denova-updates/") {
		t.Fatalf("non-relative log path: %s", st.LogPath)
	}

	// ConfirmReady requires matching target version.
	for _, ver := range []string{"0.1.0", "0.2.0"} {
		mp := filepath.Join(t.TempDir(), manifestFileName)
		t.Setenv("DENOVA_UPDATE_MANIFEST", mp)
		t.Setenv("DENOVA_UPDATE_ID", "rid")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(Status{ID: "rid", Phase: PhaseStarting, CurrentVersion: ver, Version: "0.2.0"})
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		err := ConfirmReady(ctx, srv.URL, "0.2.0")
		cancel()
		srv.Close()
		if (ver == "0.1.0") == (err == nil) {
			t.Fatalf("ConfirmReady(%s) = %v", ver, err)
		}
	}
}

type updateTestPackageContents struct {
	Executable, Updater, Web, Skill, Ripgrep, License string
}

func writeUpdateTestPackage(t *testing.T, root string, c updateTestPackageContents) {
	t.Helper()
	for _, d := range []string{"web", filepath.Join("skills", "demo"), "tools", filepath.Join("licenses", "ripgrep")} {
		_ = os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	for p, body := range map[string]string{
		"nova": c.Executable, updaterExecutableName(): c.Updater,
		filepath.Join("web", "index.html"): c.Web, filepath.Join("skills", "demo", "SKILL.md"): c.Skill,
		filepath.Join("tools", hostruntime.RipgrepExecutableName()): c.Ripgrep,
		filepath.Join("licenses", "ripgrep", "LICENSE-MIT"):         c.License + " MIT",
		filepath.Join("licenses", "ripgrep", "UNLICENSE"):           c.License + " Unlicense",
	} {
		if err := os.WriteFile(filepath.Join(root, p), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q (err=%v), want %q", path, got, err, want)
	}
}

func acknowledgeTestLaunch(_ string, _ []string, env []string) error {
	var path, id string
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "DENOVA_UPDATE_MANIFEST="); ok {
			path = v
		}
		if v, ok := strings.CutPrefix(item, "DENOVA_UPDATE_ID="); ok {
			id = v
		}
	}
	if path == "" {
		return nil
	}
	return writeJSONFile(path+".ready", id, 0o600)
}
