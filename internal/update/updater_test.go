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

var (
	discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))
	notAlive      = func(int) bool { return false }
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplySchedulerAndBrokenOutputHandoff(t *testing.T) {
	dir := t.TempDir()
	updater, manifest := filepath.Join(dir, updaterExecutableName()), filepath.Join(dir, manifestFileName)
	_ = os.WriteFile(updater, []byte("u"), 0o755)
	_ = os.WriteFile(manifest, []byte("{}"), 0o644)
	started, cleaned, exited := make(chan []string, 1), make(chan struct{}), make(chan int, 1)
	must(t, (applySchedule{
		delay: 10 * time.Millisecond, manifestPath: manifest, updaterExe: updater,
		sleep: func(time.Duration) {}, logger: discardLogger,
		start:    func(exe string, args, _ []string) error { started <- append([]string{exe}, args...); return nil },
		shutdown: func() { close(cleaned) },
		exit: func(code int) {
			select {
			case <-cleaned:
			default:
				t.Error("exit before shutdown")
			}
			exited <- code
		},
	}).run(context.Background()))
	if got := <-started; !reflect.DeepEqual(got, []string{updater, updater, "--manifest", manifest}) || <-exited != 0 {
		t.Fatalf("unexpected scheduler invocation: %#v", got)
	}
	fail := errors.New("handoff failed")
	if err := (applySchedule{manifestPath: manifest, updaterExe: updater, start: func(string, []string, []string) error { return fail }, exit: func(int) { t.Error("exited on failure") }}).run(context.Background()); !errors.Is(err, fail) {
		t.Fatalf("expected handoff failure, got %v", err)
	}

	_, source, mp, m := newStagedManifestFixture(t, "handoff-out", phaseWaiting, updateTestPackageContents{}, updateTestPackageContents{Executable: "new", Updater: "new", Skill: "new", Ripgrep: "new", License: "new"})
	_ = writeManifest(mp, m)
	exe, _ := os.Executable()
	r, w, _ := os.Pipe()
	_ = r.Close()
	defer w.Close()
	cmd := exec.Command(exe, "-test.run=^TestApplyProcessBrokenOutputParent$", "--", mp)
	cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), "DENOVA_TEST_APPLY_PARENT=1"), w, w
	must(t, cmd.Run())
	if logData, _ := os.ReadFile(filepath.Join(filepath.Dir(source), applyLogFileName)); !strings.Contains(string(logData), "helper updater output") {
		t.Fatalf("log missing helper output: %q", logData)
	}
	m, _ = readManifest(mp)
	_ = os.Remove(m.LogPath)
	_ = os.Remove(mp + ".accepted")
	_ = os.Mkdir(m.LogPath, 0o700)
	if err := startApplyProcess(exe, []string{exe, "-test.run=^TestApplyProcessHelper$", "--", mp}, append(os.Environ(), "DENOVA_TEST_APPLY_HELPER=1")); err == nil || !strings.Contains(err.Error(), "open updater output log") {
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
	if startApplyProcess(exe, []string{exe, "-test.run=^TestApplyProcessHelper$", "--", os.Args[len(os.Args)-1]}, append(os.Environ(), "DENOVA_TEST_APPLY_HELPER=1")) != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func newStagedManifestFixture(t *testing.T, id string, state Phase, oldPkg, newPkg updateTestPackageContents) (install, source, mp string, m applyManifest) {
	t.Helper()
	install = t.TempDir()
	source = filepath.Join(updateDataDir(install), "pending-test", releasePackageRootName)
	writeUpdateTestPackage(t, install, oldPkg)
	writeUpdateTestPackage(t, source, newPkg)
	mp = filepath.Join(filepath.Dir(source), manifestFileName)
	m = applyManifest{ID: id, State: state, Version: "0.2.0", InstallDir: install, SourceDir: source, BackupDir: filepath.Join(filepath.Dir(source), "backup"), TargetExecutable: filepath.Join(install, "nova"), UpdaterExecutable: filepath.Join(source, updaterExecutableName())}
	return
}

func TestRunUpdaterApplyRollbackAndRecovery(t *testing.T) {
	install, _, mp, m := newStagedManifestFixture(t, "happy", PhaseStaged,
		updateTestPackageContents{Executable: "old", Updater: "old-u", Web: "old-w", Skill: "old-s", Ripgrep: "old-rg", License: "old"},
		updateTestPackageContents{Executable: "new", Updater: "new-u", Web: "new-w", Skill: "new-s", Ripgrep: "new-rg", License: "new"},
	)
	m.CurrentPID, m.RelaunchArgs = 12345, []string{m.TargetExecutable, "--port", "8080", "--no-open"}
	_ = writeManifest(mp, m)
	var launched string
	must(t, RunUpdater(context.Background(), mp, UpdaterOptions{
		ProcessAlive: notAlive,
		StartProcess: func(exe string, args, env []string) error {
			launched = exe
			return acknowledgeTestLaunch(exe, args, env)
		},
	}))
	assertFileContent(t, m.TargetExecutable, "new")
	assertFileContent(t, filepath.Join(install, "web", "index.html"), "old-w")
	assertFileContent(t, filepath.Join(install, "skills", "demo", "SKILL.md"), "new-s")
	assertFileContent(t, filepath.Join(m.BackupDir, "nova"), "old")
	if launched != m.TargetExecutable {
		t.Fatalf("launched = %q", launched)
	}

	_, _, mp2, m2 := newStagedManifestFixture(t, "rb", PhaseStaged,
		updateTestPackageContents{Executable: "old", Updater: "old", Skill: "old", Ripgrep: "old", License: "old"},
		updateTestPackageContents{Executable: "new", Updater: "new", Skill: "new", Ripgrep: "new", License: "new"},
	)
	_ = writeManifest(mp2, m2)
	launchErr := errors.New("launch failed")
	if err := RunUpdater(context.Background(), mp2, UpdaterOptions{ProcessAlive: notAlive, StartProcess: func(string, []string, []string) error { return launchErr }}); !errors.Is(err, launchErr) {
		t.Fatalf("expected launchErr, got %v", err)
	}
	assertFileContent(t, m2.TargetExecutable, "old")

	m2.ID, m2.State = "ready-fail", PhaseStaged
	_ = writeManifest(mp2, m2)
	if RunUpdater(context.Background(), mp2, UpdaterOptions{ProcessAlive: notAlive, ReadyTimeout: 20 * time.Millisecond, StartProcess: func(string, []string, []string) error { return writeJSONFile(mp2+".ready", "wrong", 0o600) }}) == nil {
		t.Fatal("accepted wrong ready id")
	}
	assertFileContent(t, m2.TargetExecutable, "new")
	if got, _ := readManifest(mp2); got.State != phaseFailed || got.Error == "" {
		t.Fatalf("expected phaseFailed: %+v", got)
	}

	for _, phase := range []Phase{phaseApplying, phaseRollingBack} {
		inst, _, p, rm := newStagedManifestFixture(t, "rec", phase,
			updateTestPackageContents{Executable: "old", Updater: "old", Web: "old-w", Skill: "old", Ripgrep: "old", License: "old"},
			updateTestPackageContents{Executable: "new"},
		)
		_ = backupUpdate(&rm)
		_ = os.WriteFile(rm.TargetExecutable, []byte("new"), 0o755)
		_ = os.RemoveAll(filepath.Join(inst, "skills"))
		_ = os.WriteFile(filepath.Join(inst, "README.md"), []byte("new-only"), 0o600)
		_ = os.MkdirAll(filepath.Join(inst, ".denova"), 0o755)
		_ = os.WriteFile(filepath.Join(inst, ".denova", "data"), []byte("safe"), 0o600)
		_ = writeManifest(p, rm)
		if RunUpdater(context.Background(), p, UpdaterOptions{ProcessAlive: notAlive, StartProcess: func(string, []string, []string) error { return nil }, LogOutput: io.Discard}) == nil {
			t.Fatal("recovery must return error")
		}
		must(t, rollbackUpdate(context.Background(), rm, discardLogger))
		assertFileContent(t, rm.TargetExecutable, "old")
		assertFileContent(t, filepath.Join(inst, ".denova", "data"), "safe")
		if _, err := os.Stat(filepath.Join(inst, "README.md")); !os.IsNotExist(err) {
			t.Fatal("new-only file survived rollback")
		}
	}
}

func TestHandoffRetryOriginLockReadinessAndSlowShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		if err := waitForProcessExit(context.Background(), 123, UpdaterOptions{ProcessAlive: func(int) bool { return time.Since(started) < 90*time.Second }}, discardLogger); err != nil || time.Since(started) < 90*time.Second {
			t.Fatalf("abandoned slow shutdown: %v", err)
		}
	})

	t.Setenv("DENOVA_UPDATE_FROM_VERSION", "0.5.1")
	for _, tc := range []struct {
		state  Phase
		origin string
	}{{phaseStarting, "0.6.0"}, {phaseFailed, ""}} {
		_ = startRelaunch(context.Background(), "m", applyManifest{ID: "x", State: tc.state, PreviousVersion: "0.6.0", TargetExecutable: "denova", RelaunchArgs: []string{"denova", "--no-open"}}, UpdaterOptions{
			StartProcess: func(_ string, _ []string, env []string) error {
				if (tc.origin != "") != slices.Contains(env, "DENOVA_UPDATE_FROM_VERSION=0.6.0") {
					t.Fatalf("state=%s origin mismatch", tc.state)
				}
				return nil
			},
		}, discardLogger)
	}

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

	unlock, err := lockInstallation(inst)
	must(t, err)
	if _, _, err := svc.lockOperation(); !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("expected busy: %v", err)
	}
	unlock()
	if !strings.HasPrefix(st.LogPath, ".denova-updates/") {
		t.Fatalf("non-relative log path: %s", st.LogPath)
	}

	for _, ver := range []string{"0.1.0", "0.2.0"} {
		t.Setenv("DENOVA_UPDATE_MANIFEST", filepath.Join(t.TempDir(), manifestFileName))
		t.Setenv("DENOVA_UPDATE_ID", "rid")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(Status{ID: "rid", Phase: phaseStarting, CurrentVersion: ver, Version: "0.2.0"})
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
		must(t, os.WriteFile(filepath.Join(root, p), []byte(body), 0o755))
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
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
