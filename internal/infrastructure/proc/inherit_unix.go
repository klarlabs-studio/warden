//go:build unix

package proc

import (
	"os"
	"strconv"
	"syscall"
)

// CloseInheritedOnExec marks every descriptor above stderr that this process
// holds close-on-exec, so no child (a gate step runs repository code)
// inherits one (#486). Go opens its own files close-on-exec, but it leaves the
// descriptors a process was started with as they were: whatever the parent
// (a shell, git, a CI runner, an agent harness) left open reached every step.
// The descriptors stay open in this process.
//
// It lists /dev/fd, which macOS and Linux provide; when it cannot, it
// reports the error and changes nothing.
func CloseInheritedOnExec() error {
	dir, err := os.Open("/dev/fd")
	if err != nil {
		return err
	}
	// Names only: stat'ing an entry (ReadDir does) fails on macOS for a
	// descriptor that is gone by then, such as this directory's own handle.
	names, err := dir.Readdirnames(-1)
	_ = dir.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil || fd <= 2 {
			continue
		}
		// The directory's own handle is listed and now closed; marking a
		// closed number fails harmlessly.
		syscall.CloseOnExec(fd)
	}
	return nil
}
