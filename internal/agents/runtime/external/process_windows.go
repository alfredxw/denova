package external

import (
	"os/exec"
	"syscall"
)

// ConfigureProcess hides the console window for external runtime child
// processes on Windows.
func ConfigureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
