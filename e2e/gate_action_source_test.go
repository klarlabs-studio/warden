package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The warden-gate action on a re-attested squash commit whose source is on no
// branch, in the fresh clone a CI job has: refused with the notes alone,
// accepted once the action's own step fetched the source commit.
func TestGoldenFleet_GateActionFetchesTheSourceOfAReattestedSquash(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX action")
	}
	data, err := os.ReadFile("../.github/actions/warden-gate/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Runs struct {
			Steps []struct{ Name, Run string }
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	steps := map[string]string{}
	for _, st := range action.Runs.Steps {
		steps[st.Name] = strings.ReplaceAll(st.Run, "${{ inputs.remote }}", "origin")
	}

	s, head, squash := newSquashRepo(t, "hooks: { pre_push: true }\nsteps: { pre_push: [lint] }\ncommands:\n  lint: \"true\"\nrules: []\n")
	// The PR branch's real push, through the hook: it publishes the note and
	// keeps the commit under refs/warden/attested.
	s.git("checkout", "-q", "feature")
	push := exec.Command("git", "push", "origin", "feature")
	push.Dir = s.dir
	push.Env = append(os.Environ(), "WARDEN_CONFIG_DIR="+s.keyDir, "PATH="+filepath.Dir(wardenBin)+":"+os.Getenv("PATH"))
	pushed, _ := push.CombinedOutput() // refused by git when warden pushed itself
	s.git("checkout", "-q", "main")
	if out, err := exec.Command("git", "ls-remote", s.remote, "refs/heads/feature", "refs/warden/attested/"+head).CombinedOutput(); err != nil || strings.Count(string(out), head) != 3 {
		t.Fatalf("fixture: the branch or its kept commit is not at the remote: %v\n%s\n%s", err, out, pushed)
	}
	if out, code := s.run("reattest", "--commit", squash, "--push"); code != 0 {
		t.Fatalf("reattest: %d\n%s", code, out)
	}
	// The forge deletes the merged branch.
	s.git("push", "--no-verify", "-q", "origin", "--delete", "feature")

	clone := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = clone
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	step := func(name string, env ...string) (string, int) {
		t.Helper()
		if steps[name] == "" {
			t.Fatalf("the action has no step %q", name)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", steps[name])
		cmd.Dir = clone
		cmd.Env = append(os.Environ(), append([]string{
			"PATH=" + filepath.Dir(wardenBin) + ":" + os.Getenv("PATH"), "WARDEN_CONFIG_DIR=" + t.TempDir(),
			"GITHUB_STEP_SUMMARY=" + filepath.Join(t.TempDir(), "summary"), "INPUT_REMOTE=origin",
			"IN_BASE=" + s.revParse(squash+"^"), "IN_HEAD=" + squash, "KEY=" + s.fingerprint(),
			"REQUIRE_SIGNED=true", "SKIP_MERGES=true", "MIN_PROFILE=", "REQUIRE_REFERENCE_STEPS=false",
		}, env...)...)
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	const fetch, gate, none = "Fetch the source commits of re-attested notes", "Gate the range", "no source commits fetched"

	git("clone", "-q", "file://"+s.remote, ".")
	if exec.Command("git", "-C", clone, "cat-file", "-e", head).Run() == nil {
		t.Fatal("fixture: the clone has the source commit")
	}
	// A tag made since, which a fetch of the source commit would bring along.
	s.git("push", "--no-verify", "-q", "origin", head+":refs/tags/on-the-source")
	if out, code := step("Fetch warden notes"); code != 0 {
		t.Fatalf("fetch the notes: %d %s", code, out)
	}
	git("remote", "add", "bare", t.TempDir())
	git("init", "-q", "--bare", git("remote", "get-url", "bare"))
	// A remote that has no such refs, and one that cannot be read: the step
	// says so and passes, and the gate is as strict as before.
	for _, remote := range []string{"bare", "nowhere"} {
		if out, code := step(fetch, "INPUT_REMOTE="+remote); code != 0 || strings.Count(out, none) != 1 {
			t.Errorf("remote %s: %d, want 0 and one line about it\n%s", remote, code, out)
		}
		if out, code := step(gate); code != 1 {
			t.Fatalf("without the source commit: %d, want 1\n%s", code, out)
		}
	}

	refs := func() string {
		return git("for-each-ref", "refs/heads", "refs/tags", "refs/remotes") + git("rev-parse", "HEAD")
	}
	before := refs()
	if out, code := step(fetch); code != 0 || strings.Contains(out, none) {
		t.Fatalf("fetch the source: %d\n%s", code, out)
	}
	if after := refs(); after != before {
		t.Errorf("the fetch changed branches, tags or HEAD:\n%s\nwas\n%s", after, before)
	}
	if out, code := step(gate); code != 0 {
		t.Errorf("with the source commit: %d, want 0\n%s", code, out)
	}
}
