//go:build unix

package proc

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// #486: a descriptor this process inherited without close-on-exec (made here
// with dup, which never sets it) reaches every child, until
// CloseInheritedOnExec marks it. A step is such a child, running repository
// code.
func TestCloseInheritedOnExec(t *testing.T) {
	f, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()

	childSees := func() bool {
		t.Helper()
		out, err := exec.Command("sh", "-c", fmt.Sprintf("if [ -e /dev/fd/%d ]; then echo open; else echo closed; fi", fd)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)) == "open"
	}
	if !childSees() {
		t.Fatalf("fixture: the child must see descriptor %d before the call", fd)
	}
	if err := CloseInheritedOnExec(); err != nil {
		t.Fatal(err)
	}
	if childSees() {
		t.Fatalf("descriptor %d still reaches a child after CloseInheritedOnExec", fd)
	}
	// The descriptor stays open in this process: only children lose it.
	if err := syscall.Fstat(fd, &syscall.Stat_t{}); err != nil {
		t.Fatalf("descriptor %d was closed in this process: %v", fd, err)
	}
	// stdin, stdout and stderr still reach a child.
	out, err := exec.Command("sh", "-c", "[ -e /dev/fd/2 ] && echo ok").Output()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("stderr no longer reaches a child: %q %v", out, err)
	}
}
