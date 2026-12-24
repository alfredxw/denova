package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsDefaultShellPrefersPwshAndIgnoresComspec(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("COMSPEC", `C:\Windows\System32\cmd.exe`)
	if got := platformDefaultShell(); got != "powershell.exe" {
		t.Fatalf("default without pwsh = %q, want powershell.exe", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "pwsh.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := platformDefaultShell(); got != "pwsh.exe" {
		t.Fatalf("default with pwsh = %q, want pwsh.exe", got)
	}
}

func TestWindowsShellExecution(t *testing.T) {
	if os.Getenv("DENOVA_TEST_WINDOWS_SHELLS") != "1" {
		t.Skip("set DENOVA_TEST_WINDOWS_SHELLS=1 to verify installed Windows shells")
	}
	for _, shell := range []string{"pwsh.exe", "wsl.exe"} {
		t.Run(shell, func(t *testing.T) {
			cwd := filepath.Join(t.TempDir(), "workspace with spaces 中文")
			if err := os.Mkdir(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cwd, "sentinel.txt"), []byte("ok"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-NoProfile", "-Command", `if (Test-Path -LiteralPath './sentinel.txt') { Write-Output ('denova-' + 'cwd-ok') }; exit`}
			if shell == "wsl.exe" {
				args = []string{"--exec", "sh", "-c", `test -f ./sentinel.txt && printf 'denova-%s\n' 'cwd-ok'; exit`}
			}
			m := NewManager(Config{Enabled: true, Shell: shell})
			t.Cleanup(m.CloseAll)
			s, err := m.Create(Spec{Cwd: cwd, Args: args})
			if err != nil {
				t.Fatal(err)
			}
			if s.Info().Command != shell {
				t.Fatalf("shell fell back: %+v", s.Info())
			}
			hist, out, detach := s.Attach(16)
			defer detach()
			var captured strings.Builder
			captured.Write(hist)
			if strings.Contains(string(hist), "\x1b[6n") {
				_ = s.Write([]byte("\x1b[1;1R"))
			}
			deadline := time.After(15 * time.Second)
			for !strings.Contains(captured.String(), "denova-cwd-ok") {
				select {
				case chunk, ok := <-out:
					captured.Write(chunk)
					if strings.Contains(string(chunk), "\x1b[6n") {
						_ = s.Write([]byte("\x1b[1;1R"))
					}
					if !ok {
						t.Fatalf("shell exited before command succeeded: %q", captured.String())
					}
				case <-deadline:
					t.Fatalf("shell did not execute in project directory: %q", captured.String())
				}
			}
		})
	}
}
