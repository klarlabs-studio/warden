//go:build unix

package existinghook

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// allowed refuses a hook another user could have written, and one git would
// not run.
func allowed(path string, fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others (%v); chmod go-w it", path, fi.Mode().Perm())
	}
	if fi.Mode().Perm()&0o100 == 0 {
		return fmt.Errorf("%s is not executable, so git does not run it; chmod u+x it or remove it", path)
	}
	return nil
}

func command(path string, args []string) *exec.Cmd { return exec.Command(path, args...) }

// group arranges how the hook can be ended, and returns the function that
// does it: politely, or for good (kill). ended says that the hook itself was
// already waited for.
//
// Without a terminal the hook leads a process group of its own, and all of it
// is ended. On a terminal it stays in the foreground group with git and
// warden: a group of its own would be in the background, where a prompt for a
// password stops the hook for ever. There the terminal itself sends Ctrl-C to
// the whole group, so everything the hook started gets it too.
func group(cmd *exec.Cmd) func(kill, ended bool) {
	shared := foreground()
	if !shared {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return func(kill, ended bool) {
		if shared && ended {
			return // its pid may be another process's by now
		}
		sig := syscall.SIGTERM
		if kill {
			sig = syscall.SIGKILL
		}
		pid := cmd.Process.Pid
		if !shared {
			pid = -pid
		}
		_ = syscall.Kill(pid, sig)
	}
}

// foreground reports whether this process is in the foreground group of a
// terminal.
func foreground() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer func() { _ = tty.Close() }()
	pgrp, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}
