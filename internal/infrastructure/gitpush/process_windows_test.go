package gitpush

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// The shell of Git for Windows leaves ended processes in the chain to git. As
// long as somebody holds a handle to one, it still says who started it.
func TestReadProcess_EndedButHeld(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "exit 0")
	if err := cmd.Start(); err != nil { // Start holds a handle until Wait
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Wait() }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, alive, err := readState(pid); err != nil {
			t.Fatal(err)
		} else if !alive {
			break
		}
		if time.Now().After(end) {
			t.Fatal("it does not end")
		}
	}
	p, err := readProcess(pid)
	if err != nil || p.parent != os.Getpid() || len(p.argv) != 0 || p.started == 0 {
		t.Errorf("%+v, %v; want its parent %d and no command line", p, err, os.Getpid())
	}
}
