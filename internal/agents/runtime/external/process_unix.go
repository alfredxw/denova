//go:build !windows

package external

import "os/exec"

// ConfigureProcess applies platform-specific settings to an external runtime
// child process before Start.
func ConfigureProcess(cmd *exec.Cmd) {}
