//go:build integration

package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run on native Windows, Linux and macOS; cross compilation cannot exercise file
// locks, process handles, executable replacement or the shutdown handoff.
func TestUpdaterProcessHandoffAndRecovery(t *testing.T) {
	root, exeName := t.TempDir(), "denova"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	fixture, updater := filepath.Join(root, "fixture"+filepath.Ext(exeName)), filepath.Join(root, updaterExecutableName())
	for _, build := range []struct{ target, pkg string }{{fixture, "./testdata/app"}, {updater, "../../cmd/denova-updater"}} {
		if output, err := exec.Command("go", "build", "-ldflags", "-X denova/internal/buildinfo.Version=0.2.0", "-o", build.target, build.pkg).CombinedOutput(); err != nil {
			t.Fatalf("build process fixture: %v\n%s", err, output)
		}
	}
	for _, sc := range []struct {
		name  string
		phase Phase
		move  bool
	}{
		{"normal", PhaseStaged, false}, {"interrupted", phaseApplying, false},
		{"moved staged", PhaseStaged, true}, {"moved completed", phaseSucceeded, true}, {"moved interrupted", phaseApplying, true},
	} {
		t.Run(sc.name, func(t *testing.T) {
			recovering, completed := sc.phase == phaseApplying, sc.phase == phaseSucceeded
			install := t.TempDir()
			source := filepath.Join(updateDataDir(install), "pending-test", "denova")
			writeUpdateTestPackage(t, install, updateTestPackageContents{Skill: "old skill"})
			writeUpdateTestPackage(t, source, updateTestPackageContents{Skill: "new skill"})
			target := filepath.Join(install, exeName)
			for _, cp := range [][2]string{{fixture, target}, {fixture, filepath.Join(source, exeName)}, {updater, filepath.Join(source, updaterExecutableName())}} {
				must(t, copyFile(cp[0], cp[1], 0o755))
			}
			m := applyManifest{
				ID: "process-test", State: sc.phase, Version: "0.2.0",
				InstallDir: install, SourceDir: source, BackupDir: filepath.Join(filepath.Dir(source), "backup"),
				TargetExecutable: target, UpdaterExecutable: filepath.Join(source, updaterExecutableName()),
				RelaunchArgs: []string{target, "--port", "0", "--no-open"}, LogPath: filepath.Join(filepath.Dir(source), "apply.log"),
			}
			path := filepath.Join(filepath.Dir(source), manifestFileName)
			if recovering {
				must(t, backupUpdate(&m))
				_ = os.RemoveAll(filepath.Join(install, "skills"))
				m.State = phaseApplying
			}
			must(t, writeManifest(path, m))
			must(t, writePendingManifestRef(updateDataDir(install), path))
			if sc.move {
				moved := filepath.Join(t.TempDir(), "portable")
				must(t, os.Rename(install, moved))
				install = moved
				var err error
				path, err = readPendingManifestRef(updateDataDir(install))
				must(t, err)
				m, err = readManifest(path)
				must(t, err)
				target = m.TargetExecutable
			}
			logFile, err := os.Create(filepath.Join(install, "process.log"))
			must(t, err)
			defer logFile.Close()
			cmd := exec.Command(target, "--port", "0", "--no-open")
			cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = append(os.Environ(), "DENOVA_UPDATE_TEST_ROOT="+install), install, logFile, logFile
			must(t, cmd.Start())
			// Reap immediately on Unix so an exited child stops answering kill(pid, 0).
			finished := make(chan error, 1)
			go func() {
				defer func() {
					if v := recover(); v != nil {
						finished <- fmt.Errorf("wait panicked: %v", v)
					}
				}()
				finished <- cmd.Wait()
			}()
			defer func() {
				_ = cmd.Process.Kill()
				<-finished
				if data, err := os.ReadFile(filepath.Join(install, "pid")); err == nil {
					if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid != cmd.Process.Pid {
						if p, err := os.FindProcess(pid); err == nil {
							_ = p.Kill()
							_ = p.Release()
						}
					}
				}
				if t.Failed() {
					for _, diag := range []string{filepath.Join(install, "process.log"), m.LogPath, path, path + ".accepted"} {
						data, err := os.ReadFile(diag)
						t.Logf("%s: %s (read error: %v)", diag, data, err)
					}
				}
			}()
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			baseURL := ""
			startCtx, cancelStart := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancelStart()
			if err := pollUntil(startCtx, 50*time.Millisecond, func() (bool, error) {
				if data, err := os.ReadFile(filepath.Join(install, "port")); err == nil {
					baseURL = "http://127.0.0.1:" + string(data)
					if resp, err := client.Get(baseURL + "/api/update/status"); err == nil {
						_ = resp.Body.Close()
						return true, nil
					}
				}
				return false, nil
			}); err != nil {
				t.Fatal("app never started")
			}
			if !recovering && !completed {
				applyClient := &http.Client{Timeout: applyHandoffTimeout + 5*time.Second}
				defer applyClient.CloseIdleConnections()
				resp, err := applyClient.Post(baseURL+"/apply", "application/json", nil)
				must(t, err)
				var applied ApplyResult
				err = json.NewDecoder(resp.Body).Decode(&applied)
				_ = resp.Body.Close()
				if resp.StatusCode != 200 || err != nil || applied.ID != m.ID {
					t.Fatalf("handoff failed: %+v %v HTTP %d", applied, err, resp.StatusCode)
				}
			}
			wantPhase, wantSkill := phaseSucceeded, "new skill"
			if recovering {
				wantPhase, wantSkill = phaseFailed, "old skill"
			} else if completed {
				wantSkill = "old skill"
			}
			waitCtx, cancelWait := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancelWait()
			if err := pollUntil(waitCtx, 50*time.Millisecond, func() (bool, error) {
				actual, err := readManifest(path)
				return err == nil && actual.State == wantPhase, nil
			}); err != nil {
				actual, rerr := readManifest(path)
				t.Fatalf("update did not finish: %+v %v", actual, rerr)
			}
			assertFileContent(t, filepath.Join(install, "skills", "demo", "SKILL.md"), wantSkill)
			if !completed {
				assertFileContent(t, filepath.Join(m.BackupDir, "skills", "demo", "SKILL.md"), "old skill")
			}
			if !recovering && !completed {
				assertFileContent(t, filepath.Join(install, "closed"), "closed before exit")
			}
			resp, err := client.Get(baseURL + "/api/update/status")
			must(t, err)
			defer resp.Body.Close()
			var status Status
			if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || status.Phase != wantPhase {
				t.Fatalf("running status: %+v %v", status, err)
			}
		})
	}
}
