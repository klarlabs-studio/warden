package git

import (
	"os"
	"strings"
	"testing"
)

// In read-only mode a subcommand that could fetch, write or start a program
// the configuration names is refused, whatever asks for it.
func TestReadOnly_RefusesAnythingButReading(t *testing.T) {
	r := &Repo{Dir: newTestRepo(t)}
	restore := ReadOnly()
	defer restore()
	if _, err := r.run("rev-parse", "HEAD"); err != nil {
		t.Errorf("reading: %v", err)
	}
	for _, args := range [][]string{{"fetch", "origin"}, {"status"}, {"diff"}, {"show", "HEAD"}, {"log", "-1"}, {"update-ref", "refs/x", "HEAD"}, {"-c", "a=b", "status"}} {
		if _, err := r.run(args...); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("git %v: %v", args, err)
		}
	}
	if os.Getenv("GIT_NO_LAZY_FETCH") != "1" {
		t.Error("lazy fetching is not off")
	}
	restore()
	if _, err := r.run("status"); err != nil {
		t.Errorf("after restore: %v", err)
	}
	if _, set := os.LookupEnv("GIT_NO_LAZY_FETCH"); set {
		t.Error("the environment was not restored")
	}
}
