package cli

import (
	"strings"
	"testing"
)

const targetLanes = `commands:
  unit: "true"
  e2e: "true"
  fuzz: "true"
steps:
  pre_push: [unit]
  release: [e2e]
  schedule: [fuzz]
`

func lanesIn(push, release, schedule string) string {
	return strings.NewReplacer("pre_push: [unit]", "pre_push: ["+push+"]",
		"release: [e2e]", "release: ["+release+"]", "schedule: [fuzz]", "schedule: ["+schedule+"]").Replace(targetLanes)
}

// branchWith commits yaml on a branch off main and gates it, returning the key
// that signed its note.
func branchWith(t *testing.T, yaml string) (key string) {
	t.Helper()
	return branchFrom(t, targetLanes, yaml)
}

// branchFrom is branchWith with target committed on main.
func branchFrom(t *testing.T, target, yaml string) (key string) {
	t.Helper()
	laneRepo(t, target)
	gitHere(t, "checkout", "-q", "-b", "change")
	writeConfig(t, ".", yaml)
	gitHere(t, "commit", "-q", "--allow-empty", "--no-verify", "-am", "change")
	if code, out, errb := run("run", "pre-push", "--attest-only"); code != 0 {
		t.Fatalf("gate: %d %s%s", code, out, errb)
	}
	head := gitHere(t, "rev-parse", "HEAD")
	svc, err := newService(autoApprover{})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := svc.Repo().ReadNote(head)
	if err != nil || rec == nil {
		t.Fatalf("no note: %v", err)
	}
	return rec.SignerFingerprint()
}

// verify --against names what the target lists for a release or a schedule and
// the commit does not, and --require-reference-steps fails on it.
func TestVerifyAgainst_CoversTheReleaseAndScheduleLists(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		names []string // nil: nothing to name
	}{
		"removed from release":      {lanesIn("unit", "", "fuzz"), []string{"e2e (release)"}},
		"moved to the schedule":     {lanesIn("unit", "", "fuzz, e2e"), []string{"e2e (release)"}},
		"removed from the schedule": {lanesIn("unit", "e2e", ""), []string{"fuzz (schedule)"}},
		"moved from the push":       {lanesIn("", "e2e, unit", "fuzz"), []string{"did not: unit"}},
		"unchanged":                 {targetLanes, nil},
		"a step added":              {lanesIn("unit", "e2e, unit", "fuzz"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			key := branchWith(t, tc.yaml)
			code, out, errb := run("verify", "--against", "main", "--key", key)
			if code != 0 {
				t.Fatalf("report: %d %s%s", code, out, errb)
			}
			for _, want := range tc.names {
				if !strings.Contains(out, want) {
					t.Errorf("report misses %q:\n%s", want, out)
				}
			}
			code, out, errb = run("verify", "--against", "main", "--require-reference-steps", "--key", key)
			if want := min(len(tc.names), 1); code != want {
				t.Errorf("required: exit %d, want %d\n%s%s", code, want, out, errb)
			}
			code, out, errb = run("verify", "--range", "main..HEAD", "--require-reference-steps", "--key", key)
			if want := min(len(tc.names), 1); code != want {
				t.Errorf("range: exit %d, want %d\n%s%s", code, want, out, errb)
			}
			for _, w := range tc.names {
				if !strings.Contains(out, w) {
					t.Errorf("range misses %q:\n%s", w, out)
				}
			}
			if tc.names == nil && strings.Contains(out+errb, "no longer lists") {
				t.Errorf("named without a change:\n%s", out)
			}
		})
	}
}

// With --against, the reference's release steps must have passed too, and a
// reference that cannot be read is not met.
func TestVerifyRelease_Against(t *testing.T) {
	release := func(t *testing.T, yaml string) (key string) {
		t.Helper()
		key = branchWith(t, yaml)
		if code, out, errb := run("run", "release"); code != 0 {
			t.Fatalf("release: %d %s%s", code, out, errb)
		}
		return key
	}
	verify := func(key string, more ...string) (int, string) {
		code, out, errb := run(append([]string{"verify", "--release", "--key", key}, more...)...)
		return code, out + errb
	}
	for name, yaml := range map[string]string{
		"removed from release":  lanesIn("unit", "unit", "fuzz"),
		"moved to the schedule": lanesIn("unit", "unit", "fuzz, e2e"),
		"the list emptied":      lanesIn("unit", "", "fuzz"),
	} {
		t.Run(name, func(t *testing.T) {
			key := branchWith(t, yaml)
			run("run", "release") // nothing to run where the list is empty
			if code, out := verify(key, "--against", "main"); code != 1 || !strings.Contains(out, "unmet e2e") {
				t.Errorf("%d %s", code, out)
			}
		})
	}
	t.Run("unchanged and with a step added", func(t *testing.T) {
		for _, yaml := range []string{targetLanes, lanesIn("unit", "e2e, unit", "fuzz")} {
			key := release(t, yaml)
			if code, out := verify(key, "--against", "main"); code != 0 || !strings.Contains(out, "condition met") {
				t.Errorf("%d %s", code, out)
			}
		}
	})
	t.Run("a reference that cannot be read", func(t *testing.T) {
		key := release(t, targetLanes)
		if code, out := verify(key, "--against", "no-such-branch"); code != 1 || !strings.Contains(out, "not met") {
			t.Errorf("missing: %d %s", code, out)
		}
		gitHere(t, "checkout", "-q", "-b", "broken")
		writeConfig(t, ".", "steps: [")
		gitHere(t, "commit", "-q", "--no-verify", "-am", "broken")
		gitHere(t, "checkout", "-q", "change")
		if code, out := verify(key, "--against", "broken"); code != 1 || !strings.Contains(out, "not met") {
			t.Errorf("unreadable: %d %s", code, out)
		}
		if code, out := verify(key, "--against", ""); code != 2 {
			t.Errorf("empty: %d %s", code, out)
		}
	})
}

// A step that stays in its list and counts on another platform is named with
// both, and --require-reference-steps fails on it. The advice is not to run
// the checks: running them again would end the same way.
func TestVerifyAgainst_NamesAnotherPlatformOfAListedStep(t *testing.T) {
	on := func(platform string) string {
		if platform == "" {
			return targetLanes
		}
		return targetLanes + "platforms:\n  e2e: " + platform + "\n"
	}
	for name, tc := range map[string]struct {
		target, commit string
		want           string // "": nothing to name
	}{
		"changed":   {"linux/amd64", "linux/arm64", "e2e (release: linux/amd64 on the target, linux/arm64 here)"},
		"added":     {"", "linux/arm64", "e2e (release: any platform on the target, linux/arm64 here)"},
		"removed":   {"linux/amd64", "", "e2e (release: linux/amd64 on the target, any platform here)"},
		"unchanged": {"linux/amd64", "linux/amd64", ""},
	} {
		t.Run(name, func(t *testing.T) {
			key := branchFrom(t, on(tc.target), on(tc.commit))
			if code, out, errb := run("verify", "--against", "main", "--key", key); code != 0 || !strings.Contains(out, tc.want) {
				t.Errorf("report: %d\n%s%s", code, out, errb)
			}
			for _, args := range [][]string{{"--against", "main"}, {"--range", "main..HEAD"}} {
				code, out, errb := run(append(append([]string{"verify"}, args...), "--require-reference-steps", "--key", key)...)
				if tc.want == "" {
					if code != 0 || strings.Contains(out+errb, "another platform") {
						t.Errorf("%v: %d\n%s%s", args, code, out, errb)
					}
					continue
				}
				if code != 1 || !strings.Contains(out, tc.want) || strings.Contains(out, "run the checks") || strings.Contains(out, "did not run a step") {
					t.Errorf("%v: %d\n%s%s", args, code, out, errb)
				}
				if args[0] == "--against" && !strings.Contains(out, "restore the target's lists and platforms, or have the change reviewed") {
					t.Errorf("advice:\n%s", out)
				}
			}
		})
	}
}
