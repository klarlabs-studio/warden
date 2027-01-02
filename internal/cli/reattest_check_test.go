package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReattestCheck_CommandLine(t *testing.T) {
	laneRepo(t, targetLanes)

	code, out, errb := run("reattest", "--check", "--source", "HEAD")
	if code != 1 || !strings.Contains(out, "would NOT carry") || !strings.Contains(out, "no note") {
		t.Errorf("exit %d\n%s%s", code, out, errb)
	}
	code, out, errb = run("reattest", "--check", "--source", "HEAD", "--json")
	var got struct {
		Would      bool `json:"would_carry"`
		Conditions []struct{ Name, State string }
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 1 || got.Would || len(got.Conditions) != 3 {
		t.Errorf("exit %d, %v\n%s%s", code, err, out, errb)
	}

	for _, args := range [][]string{
		{"reattest", "--check"},
		{"reattest", "--source", "HEAD"},
		{"reattest", "--tree", "HEAD"},
		{"reattest", "--json"},
		{"reattest", "--check", "--source", "HEAD", "--push"},
		{"reattest", "--check", "--source", "HEAD", "--all"},
		{"reattest", "--check", "--source", "HEAD", "--commit", "HEAD"},
		{"reattest", "--check", "--source", "HEAD", "--dry-run"},
	} {
		if code, out, errb := run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2\n%s%s", args, code, out, errb)
		}
	}
}

// An empty value is a script whose lookup found nothing: the check it asked
// for cannot be made, which is neither a yes nor a no.
func TestReattestCheck_AnEmptyValueIsAnError(t *testing.T) {
	laneRepo(t, targetLanes)
	for _, flag := range []string{"source", "tree", "runner"} {
		args := []string{"reattest", "--check", "--source", "HEAD", "--" + flag, ""}
		code, out, errb := run(args...)
		if code != 2 || out != "" || !strings.Contains(errb, "--"+flag+" is empty") {
			t.Errorf("empty --%s: exit %d\n%s%s", flag, code, out, errb)
		}
	}
}

// A head this clone does not hold is neither a yes nor a no.
func TestReattestCheck_AnUnknownHeadHasItsOwnExit(t *testing.T) {
	laneRepo(t, targetLanes)
	code, out, errb := run("reattest", "--check", "--source", strings.Repeat("a", 40))
	if code != 3 || !strings.Contains(out, "could not tell") || !strings.Contains(out, "does not hold") {
		t.Errorf("exit %d\n%s%s", code, out, errb)
	}
}

// Nothing was checked, so the answer is not no.
func TestReattestCheck_AFailedSetupCouldNotTell(t *testing.T) {
	t.Chdir(t.TempDir())
	code, out, errb := run("reattest", "--check", "--source", "HEAD")
	if code != 3 || !strings.Contains(out, "could not tell") {
		t.Errorf("exit %d\n%s%s", code, out, errb)
	}
}
