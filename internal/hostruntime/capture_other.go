//go:build !unix

package hostruntime

import "os/exec"

// Windows resolves the process environment without starting a login shell.
func configureCaptureCommand(cmd *exec.Cmd) {}
