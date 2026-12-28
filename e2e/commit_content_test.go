package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The pre-commit gate checks what the commit will contain. git hands its hook
// that content as an index of its own for every form of commit that is not a
// plain one, so each scenario makes a real commit and compares what the step
// saw with the commit git made: the tree, the changed files, the verdict.

// contentRepo is a repository whose pre-commit step writes what it sees to a
// log and refuses the word "bad".
func contentRepo(t *testing.T) (h *harness, log string) {
	t.Helper()
	h = newHarness(t)
	log = filepath.Join(t.TempDir(), "seen")
	h.write(".warden.yaml", `
hooks: { pre_commit: true }
commands:
  seen: |
    { git write-tree; echo "$WARDEN_CHANGED_FILES" | tr ' ' '\n' | sort | tr '\n' ' '; echo; echo "index ${GIT_INDEX_FILE-none}"; } > '`+log+`'
    ! grep -q bad a.txt b.txt
steps: { pre_commit: [seen] }
rules: []
`)
	h.write("a.txt", "a\n")
	h.write("b.txt", "b\n")
	h.git("add", ".")
	h.git("commit", "--no-verify", "-m", "init")
	if out, code := h.warden("init", "--pin", e2ePin, "--hooks=pre-commit"); code != 0 {
		t.Fatalf("init: %d %s", code, out)
	}
	return h, log
}

// commitWith makes a commit through the installed hook; stdin answers
// `git commit -p`.
func (h *harness) commitWith(stdin string, env []string, args ...string) (string, int) {
	h.t.Helper()
	cmd := exec.Command("git", append([]string{"commit"}, args...)...)
	cmd.Dir = h.dir
	cmd.Env = append(append(hookEnv(), "WARDEN_CONFIG_DIR="+settingsOf(h.t)), env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		h.t.Fatalf("git commit %v: %v", args, err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// sawTheCommit compares the step's log with the commit at HEAD.
func (h *harness) sawTheCommit(log, out string) {
	h.t.Helper()
	seen := strings.Split(takeLog(h.t, log), "\n")
	if len(seen) < 3 {
		h.t.Fatalf("the step did not run: %q\n%s", seen, out)
	}
	if want := h.git("rev-parse", "HEAD^{tree}"); seen[0] != want {
		h.t.Errorf("the step saw tree %s, the commit holds %s\n%s", seen[0], want, out)
	}
	want := strings.Fields(h.git("diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"))
	if got := strings.Fields(seen[1]); !slices.Equal(got, want) {
		h.t.Errorf("changed files %q, the commit changes %q", got, want)
	}
	if seen[2] != "index none" {
		h.t.Errorf("the step got the hook's index: %q", seen[2])
	}
}

func TestE2E_PreCommitChecksWhatTheCommitWillContain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		staged bool // b.txt is staged first, with content of its own
		args   []string
		stdin  string
		// another says that the staged b.txt is no part of the commit.
		another bool
	}{
		"plain":                   {args: []string{"-m", "x"}, staged: true},
		"all":                     {args: []string{"-a", "-m", "x"}},
		"all, with others staged": {args: []string{"-a", "-m", "x"}, staged: true},
		"a file":                  {args: []string{"-m", "x", "a.txt"}},
		"a file, others staged":   {args: []string{"-m", "x", "a.txt"}, staged: true, another: true},
		"only":                    {args: []string{"--only", "-m", "x", "a.txt"}, staged: true, another: true},
		"include":                 {args: []string{"--include", "-m", "x", "a.txt"}, staged: true},
		"patch":                   {args: []string{"-p", "-m", "x"}, stdin: "y\n"},
	} {
		plain := name == "plain"
		for _, linked := range []bool{false, true} {
			title := name
			if linked {
				title += ", linked worktree"
			}
			t.Run(title, func(t *testing.T) {
				t.Parallel()
				h, log := contentRepo(t)
				if linked {
					dir := filepath.Join(t.TempDir(), "linked")
					h.git("worktree", "add", "-b", "side", dir)
					h = &harness{t: t, dir: dir}
				}
				prepare := func(a, b string) {
					t.Helper()
					if tc.staged {
						h.write("b.txt", b+"\n")
						h.git("add", "b.txt")
					}
					h.write("a.txt", a+"\n")
					if plain {
						h.git("add", "a.txt")
					}
				}
				prepare("a, good", "b, good")
				if out, code := h.commitWith(tc.stdin, nil, tc.args...); code != 0 {
					t.Fatalf("a good commit was refused: %d\n%s", code, out)
				} else {
					h.sawTheCommit(log, out)
				}

				head := h.git("rev-parse", "HEAD")
				prepare("a, bad", "b, good again")
				if out, code := h.commitWith(tc.stdin, nil, tc.args...); code == 0 || h.git("rev-parse", "HEAD") != head {
					t.Fatalf("bad content was committed: %d\n%s", code, out)
				}

				// What is staged and stays out of the commit does not count.
				if tc.another {
					prepare("a, good again", "b, bad but not in this commit")
					if out, code := h.commitWith(tc.stdin, nil, tc.args...); code != 0 {
						t.Fatalf("a good commit was refused for something it does not hold: %d\n%s", code, out)
					} else {
						h.sawTheCommit(log, out)
					}
				}
			})
		}
	}
}

func TestE2E_PreCommitChecksAnAmendedCommit(t *testing.T) {
	t.Parallel()
	h, log := contentRepo(t)
	h.write("a.txt", "a, good\n")
	if out, code := h.commitWith("", nil, "-a", "--amend", "-m", "x"); code != 0 {
		t.Fatalf("amend: %d\n%s", code, out)
	}
	if seen, _, _ := strings.Cut(takeLog(t, log), "\n"); seen != h.git("rev-parse", "HEAD^{tree}") {
		t.Errorf("the step saw tree %s, not the amended commit's", seen)
	}
	head := h.git("rev-parse", "HEAD")
	h.write("a.txt", "a, bad\n")
	if out, code := h.commitWith("", nil, "-a", "--amend", "-m", "x"); code == 0 || h.git("rev-parse", "HEAD") != head {
		t.Fatalf("bad content was committed: %d\n%s", code, out)
	}
}

// A split index keeps a part of itself in a second file of the repository.
func TestE2E_PreCommitChecksACommitFromASplitIndex(t *testing.T) {
	t.Parallel()
	h, log := contentRepo(t)
	// With index.skipHash git 2.54 loses the shared part itself and commits a
	// tree without it.
	h.git("config", "index.skipHash", "false")
	h.git("config", "core.splitIndex", "true")
	h.git("update-index", "--split-index")
	h.write("a.txt", "a, good\n")
	out, code := h.commitWith("", nil, "-a", "-m", "x")
	if code != 0 {
		t.Fatalf("commit: %d\n%s", code, out)
	}
	h.sawTheCommit(log, out)
}

// A caller's own index, named by an absolute or a relative path.
func TestE2E_PreCommitChecksTheCallersIndex(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]func(h *harness) string{
		"relative": func(*harness) string { return filepath.Join(".git", "own-index") },
		"absolute": func(h *harness) string { return filepath.Join(h.dir, ".git", "own-index") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, log := contentRepo(t)
			index, err := os.ReadFile(filepath.Join(h.dir, ".git", "index"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(h.dir, ".git", "own-index"), index, 0o600); err != nil {
				t.Fatal(err)
			}
			env := []string{"GIT_INDEX_FILE=" + path(h)}
			add := func(content string) {
				t.Helper()
				h.write("a.txt", content)
				cmd := exec.Command("git", "add", "a.txt")
				cmd.Dir, cmd.Env = h.dir, h.env(env...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git add: %v\n%s", err, out)
				}
			}
			add("a, good\n")
			out, code := h.commitWith("", env, "-m", "x")
			if code != 0 {
				t.Fatalf("commit: %d\n%s", code, out)
			}
			h.sawTheCommit(log, out)
			add("a, bad\n")
			if out, code := h.commitWith("", env, "-m", "x"); code == 0 {
				t.Fatalf("bad content was committed:\n%s", out)
			}
		})
	}
}

// An index that cannot be read stops the commit. The normal one is no
// substitute: it holds something else.
func TestE2E_PreCommitStopsWhenTheIndexCannotBeRead(t *testing.T) {
	t.Parallel()
	h, log := contentRepo(t)
	h.write("a.txt", "a, good\n")
	h.git("add", "a.txt")
	h.write("garbage", "not an index")
	for name, path := range map[string]string{
		"missing": filepath.Join(".git", "missing"), "damaged": "garbage", "a folder": ".git", "no name": "",
	} {
		cmd := exec.Command(wardenBin, "run", "pre-commit")
		cmd.Dir, cmd.Env = h.dir, h.env("GIT_INDEX_FILE="+path)
		out, _ := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code == 0 || !strings.Contains(string(out), "nothing was checked") {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
		if seen := takeLog(t, log); seen != "" {
			t.Errorf("%s: the step ran and saw %q", name, seen)
		}
	}
}

// The built-in credentials step reads the files the commit changes.
func TestE2E_CredentialsAreFoundInEveryFormOfCommit(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{"all": {"-a", "-m", "x"}, "a file": {"-m", "x", "a.txt"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _ := contentRepo(t)
			h.write(".warden.yaml", "hooks: { pre_commit: true }\nsteps: { pre_commit: [credentials] }\nrules: []\n")
			h.git("commit", "--no-verify", "-am", "credentials only")
			head := h.git("rev-parse", "HEAD")
			h.write("a.txt", "token = ghp_"+strings.Repeat("aB3", 12)+"\n")
			if out, code := h.commitWith("", nil, args...); code == 0 || h.git("rev-parse", "HEAD") != head {
				t.Fatalf("a token was committed: %d\n%s", code, out)
			}
		})
	}
}

// A pass is reused for unchanged inputs. It must not be reused for the new
// content that `git commit -a` brings, and neither may the push rely on it.
func TestE2E_AnEarlierPassDoesNotCountForNewContent(t *testing.T) {
	t.Parallel()
	h, _ := contentRepo(t)
	h.write(".warden.yaml", `
hooks: { pre_commit: true }
commands: { check: "! grep -q bad a.txt" }
cache: { check: ["*.txt"] }
steps: { pre_commit: [check], pre_push: [check] }
rules: []
`)
	h.write("a.txt", "a, good\n")
	if out, code := h.commitWith("", nil, "-a", "-m", "x"); code != 0 {
		t.Fatalf("commit: %d\n%s", code, out)
	}
	h.write("b.txt", "b, good\n")
	h.git("add", "b.txt")
	if out, code := h.commitWith("", nil, "-m", "x"); code != 0 {
		t.Fatalf("commit: %d\n%s", code, out)
	}
	h.write("a.txt", "a, bad\n")
	if out, code := h.commitWith("", nil, "-a", "-m", "x"); code == 0 {
		t.Fatalf("an earlier pass was used for new content:\n%s", out)
	}
	h.git("commit", "--no-verify", "-am", "round the hook")
	if out, code := h.warden("run", "pre-push", "--attest-only"); code == 0 {
		t.Fatalf("the push relied on a pre-commit pass:\n%s", out)
	}
}

// A hook that was there before warden runs first and may stage: with
// `git commit -a` it stages into the index of that commit.
func TestE2E_PreCommitChecksWhatAKeptHookStaged(t *testing.T) {
	t.Parallel()
	h, _ := pushRepo(t)
	h.write(".warden.yaml", "commands: { lint: \"! grep -q dirty f.txt\" }\nsteps: { pre_commit: [lint], pre_push: [lint] }\n")
	h.write("f.txt", "clean\n")
	h.git("add", ".")
	h.git("commit", "--no-verify", "-m", "a lint that refuses dirty")
	existingHook(t, h, "pre-commit", "#!/bin/sh\nsed s/dirty/clean/ f.txt > f.new && cat f.new > f.txt && rm f.new && git add f.txt\n")
	h.write("f.txt", "dirty two\n")
	if out, code := h.commitWith("", nil, "-a", "-m", "formatted by the hook"); code != 0 {
		t.Fatalf("commit: %d\n%s", code, out)
	}
	if got := h.git("show", "HEAD:f.txt"); got != "clean two" {
		t.Errorf("committed %q", got)
	}
}
