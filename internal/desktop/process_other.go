//go:build !windows

package desktop

import (
	"os"
	"os/exec"
	"syscall"
)

func hideChildWindow(*exec.Cmd) {}

func terminateBackendProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Signal(syscall.SIGTERM)
}
