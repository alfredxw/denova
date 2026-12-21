package desktop

import (
	"os"
	"os/exec"
	"syscall"
)

func hideChildWindow(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }

func terminateBackendProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}
