//go:build !windows

package update

import (
	"errors"
	"os"
	"syscall"
)

func processRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func renameUpdatePath(source, target string) error { return os.Rename(source, target) }
