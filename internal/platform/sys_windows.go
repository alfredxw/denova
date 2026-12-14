//go:build windows

package platform

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureBackendProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
}

func ownBackendProcess(process *os.Process) (func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	closeJob := true
	defer func() {
		if closeJob {
			_ = windows.CloseHandle(job)
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(process.Pid))
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(handle)
	if err := windows.AssignProcessToJobObject(job, handle); err != nil {
		return nil, err
	}
	closeJob = false
	return func() { _ = windows.CloseHandle(job) }, nil
}

// A freshly written release can still be held by another Windows process.
// Keep one atomic rename and retry only transient lock/permission errors while
// its destination remains absent.
func publishReleaseDirectory(staging, destination string) error {
	deadline := time.Now().Add(time.Second)
	for attempt := 0; ; attempt++ {
		err := os.Rename(staging, destination)
		if err == nil {
			if attempt > 0 {
				slog.Info("platform_release_publish_recovered", "destination", destination, "retries", attempt)
			}
			return nil
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return err
		}
		// Leave any competing publisher's bytes intact for explicit reconciliation.
		if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			slog.Warn("platform_release_publish_retry_exhausted", "destination", destination, "error", err)
			return err
		}
		if attempt == 0 {
			slog.Warn("platform_release_publish_retry", "destination", destination, "error", err)
		}
		time.Sleep(min(50*time.Millisecond, remaining))
	}
}
