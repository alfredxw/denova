//go:build unix

package hostruntime

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureCaptureCommand(cmd *exec.Cmd) {
	// Detach from any controlling TTY so interactive shells (such as zsh -ilc)
	// are not stopped by SIGTTIN/SIGTTOU, while still making cmd the leader of
	// a dedicated process group (pgid == pid) for descendant cleanup.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
