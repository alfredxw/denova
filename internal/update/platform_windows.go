//go:build windows

package update

import (
	"errors"
	"log/slog"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const (
	processSynchronize = 0x00100000
	waitTimeout        = 0x00000102
)

func processRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(processSynchronize, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer syscall.CloseHandle(handle)
	status, err := syscall.WaitForSingleObject(handle, 0)
	return err == nil && status == waitTimeout
}

// Status readers and virus scanners can briefly deny replacement on Windows.
// Retry only the rename, keeping the synced temporary file and old target intact.
func renameUpdatePath(source, target string) error {
	deadline := time.Now().Add(time.Second)
	for attempt := 0; ; attempt++ {
		err := os.Rename(source, target)
		if err == nil || (!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_LOCK_VIOLATION)) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		if attempt == 0 {
			slog.Warn("update_file_locked_retrying", "target", target, "error", err)
		}
		time.Sleep(min(25*time.Millisecond, remaining))
	}
}
