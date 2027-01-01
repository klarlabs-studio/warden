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

// Settings the caller passes in the environment do not hold either, and come
// back afterwards.
func TestReadOnly_IgnoresSettingsFromTheEnvironment(t *testing.T) {
	r := &Repo{Dir: newTestRepo(t)}
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.fsmonitor'='/bin/false'")
	restore := ReadOnly()
	got, err := r.run("config", "--get", "core.fsmonitor")
	restore()
	if err != nil || got != "false" {
		t.Errorf("core.fsmonitor = %q %v", got, err)
	}
	if os.Getenv("GIT_CONFIG_PARAMETERS") != "'core.fsmonitor'='/bin/false'" {
		t.Error("the environment was not restored")
	}
}
