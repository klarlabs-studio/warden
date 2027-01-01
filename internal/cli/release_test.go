package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const releaseConfig = "commands:\n  e2e: \"true\"\nsteps:\n  release: [e2e]\n"

// A release may go out when every release step passed on the exact commit,
// signed by a trusted key; a later failure takes that back.
func TestVerifyRelease(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "fail")
	_, head := laneRepo(t, strings.Replace(releaseConfig, `"true"`, `"test ! -f `+flag+`"`, 1))
	verify := func(key string) (int, string) {
		code, out, errb := run("verify", "--release", "--key", key)
		return code, out + errb
	}
	if code, out, errb := run("run", "release"); code != 0 {
		t.Fatalf("release: %d %s%s", code, out, errb)
	}
	rec := published(t, gitHere(t, "remote", "get-url", "origin"), head)["release"]
	key := rec.SignerFingerprint()
	if code, out := verify(key); code != 0 || !strings.Contains(out, "release condition met") || !strings.Contains(out, "e2e") {
		t.Fatalf("met: %d %s", code, out)
	}
	// The remote's results are read, also where this clone has none.
	gitHere(t, "update-ref", "-d", "refs/notes/warden-lane/"+strings.Replace(here(), "/", "-", 1))
	if code, out := verify(key); code != 0 {
		t.Errorf("from the remote: %d %s", code, out)
	}
	if code, out := verify("0123456789abcdef"); code != 1 || !strings.Contains(out, "trusted") {
		t.Errorf("another key: %d %s", code, out)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("run", "release"); code != 1 {
		t.Fatalf("second run: %d", code)
	}
	if code, out := verify(key); code != 1 || !strings.Contains(out, "release condition not met") || !strings.Contains(out, "failed") {
		t.Errorf("after a failure: %d %s", code, out)
	}
	// A remote that cannot be asked may hold a newer failure.
	gitHere(t, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
	if code, out := verify(key); code != 1 || !strings.Contains(out, "remote") {
		t.Errorf("unreachable remote: %d %s", code, out)
	}
	if code, _, errb := run("verify", "--release"); code != 2 || !strings.Contains(errb, "--key") {
		t.Errorf("without a key: %d %s", code, errb)
	}
}

// A lane run is about the commit, its configuration included: an edit in the
// checkout does not change what is checked.
func TestRunLane_ReadsTheCommitsConfiguration(t *testing.T) {
	bare, head := laneRepo(t, strings.Replace(releaseConfig, `"true"`, `"exit 1"`, 1))
	writeConfig(t, ".", releaseConfig)
	if code, out, errb := run("run", "release"); code != 1 {
		t.Errorf("the edited command ran: %d %s%s", code, out, errb)
	}
	if rec := published(t, bare, head)["release"]; rec.LaneVerdict != "failed" {
		t.Errorf("verdict %q", rec.LaneVerdict)
	}
}
