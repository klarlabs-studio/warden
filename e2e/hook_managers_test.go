package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hookTool skips a test on a machine without tool. CI sets
// WARDEN_REQUIRE_HOOK_TOOLS, and there a missing tool is a failure: whether
// these tests run is a setting, never something a broken install decides.
func hookTool(t *testing.T, tool string) {
	t.Helper()
	if _, err := exec.LookPath(tool); err != nil {
		if os.Getenv("WARDEN_REQUIRE_HOOK_TOOLS") == "1" {
			t.Fatalf("%s is required (WARDEN_REQUIRE_HOOK_TOOLS=1) and not installed", tool)
		}
		t.Skipf("%s is not installed, so the import is not tested with the real tool; CI does it", tool)
	}
}

// managed is a repository whose hook manager's configuration was imported.
func managed(t *testing.T, files map[string]string) *goldenRepo {
	t.Helper()
	g := newGoldenRepoNoRemote(t)
	g.put(files)
	g.git("add", "-A")
	g.git("commit", "--no-verify", "-m", "hooks")
	if out, code := g.warden("import", "--write"); code != 0 {
		t.Fatalf("import: %d\n%s", code, out)
	}
	g.git("add", ".warden.yaml")
	g.git("commit", "--no-verify", "-m", "gate")
	return g
}

func (g *goldenRepo) put(files map[string]string) {
	g.t.Helper()
	for name, body := range files {
		path := filepath.Join(g.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			g.t.Fatal(err)
		}
	}
}

// expect runs a hook's gate and checks the verdict and what was said.
func (g *goldenRepo) expect(name string, env []string, hook string, pass bool, says ...string) {
	g.t.Helper()
	args := []string{"run", hook}
	if hook == "pre-push" {
		args = append(args, "--attest-only")
	}
	out, code := g.wardenEnv(env, args...)
	// Without a remote a passed push gate ends with 4: its note is local.
	if got := code == 0 || hook == "pre-push" && code == 4; got != pass {
		g.t.Errorf("%s: exit %d, want pass = %v\n%s", name, code, pass, out)
	}
	for _, want := range says {
		if !strings.Contains(out, want) {
			g.t.Errorf("%s: no word of %q\n%s", name, want, out)
		}
	}
}

func TestE2E_LefthookRunsInTheGate(t *testing.T) {
	t.Parallel()
	hookTool(t, "lefthook")
	config := func(jobs string) map[string]string {
		return map[string]string{"lefthook.yml": "output: false\npre-commit:\n  jobs:\n" + jobs}
	}
	const check = "    - name: words\n      glob: \"*.txt\"\n      run: \"! grep -l BAD {staged_files}\"\n"
	g := managed(t, config(check))
	if out, code := g.warden("init", "--pin", "v0.53.0"); code != 0 {
		t.Fatalf("init: %s", out)
	}
	g.put(map[string]string{"a.txt": "fine\n"})
	g.git("add", "a.txt")
	g.expect("a good file", nil, "pre-commit", true)
	g.expect("switched off by the environment", []string{"LEFTHOOK=0", "LEFTHOOK_EXCLUDE=words", "LEFTHOOK_OUTPUT=false"}, "pre-commit", true)

	// Lefthook installs its own hooks when it runs, unless it is told not to.
	for _, hook := range []string{"pre-commit", "pre-push"} {
		body, err := os.ReadFile(filepath.Join(g.dir, ".git", "hooks", hook))
		if err != nil || !strings.Contains(string(body), "warden-managed-hook") {
			t.Errorf("Lefthook replaced warden's %s hook: %v\n%s", hook, err, body)
		}
	}

	g.put(map[string]string{"a.txt": "BAD\n"})
	g.git("add", "a.txt")
	g.expect("a bad file", nil, "pre-commit", false)
	// The bad file is committed past the hook; the push gate finds it, although
	// nothing is staged then.
	g.git("commit", "--no-verify", "-m", "past the hook")
	g.expect("a bad commit", nil, "pre-push", false)
	g.put(map[string]string{"a.txt": "fine\n"})
	g.git("add", "a.txt")
	g.git("commit", "--no-verify", "-m", "fixed")
	g.expect("a good commit", nil, "pre-push", true)

	g.put(config("    - name: words\n      glob: \"*.none\"\n      run: \"true\"\n    - name: resting\n      skip: true\n      run: \"true\"\n"))
	g.git("add", "-A")
	g.expect("every job skipped", nil, "pre-commit", false, "Lefthook ran no hook", "words", "no matching staged files", "resting", "by condition")

	g.put(config("    - name: family\n      group:\n        jobs:\n          - name: words\n            glob: \"*.none\"\n            run: \"true\"\n"))
	g.git("add", "-A")
	g.expect("every job of a group skipped", nil, "pre-commit", false, "Lefthook ran no hook", "words")

	g.put(config("    - name: fix\n      run: echo more >> a.txt\n      stage_fixed: true\n"))
	g.git("add", "-A")
	g.expect("a job that repairs files", nil, "pre-commit", false, "changed files")

	g.git("rm", "-q", "--cached", "lefthook.yml")
	g.expect("no configuration", nil, "pre-commit", false, "Lefthook ran no hook")
}

func TestE2E_PrekRunsInTheGate(t *testing.T) {
	t.Parallel()
	hookTool(t, "prek")
	config := func(hooks string) map[string]string {
		return map[string]string{"prek.toml": "[[repos]]\nrepo = \"local\"\nhooks = [" + hooks + "]\n"}
	}
	const (
		words = `{ id = "words", name = "words", language = "system", entry = "sh -c '! grep -l BAD \"$@\"' --", files = "txt$" }`
		push  = `{ id = "push", name = "push", language = "system", entry = "sh -c 'exit ${PUSH_FAILS:-0}'", always_run = true, stages = ["pre-push"] }`
	)
	g := managed(t, config(words+", "+push))
	g.put(map[string]string{"a.txt": "fine\n"})
	g.git("add", "a.txt")
	g.expect("a good file", nil, "pre-commit", true)
	g.expect("switched off by the environment", []string{"SKIP=words", "PREK_SKIP=words", "PREK_QUIET=1"}, "pre-commit", true)
	g.git("commit", "--no-verify", "-m", "good")
	g.expect("hooks of both stages", nil, "pre-push", true)

	g.put(map[string]string{"a.txt": "BAD\n"})
	g.git("add", "a.txt")
	g.expect("a bad file", nil, "pre-commit", false)

	g.put(config(strings.Replace(words, "txt$", "none$", 1) + ", " + strings.Replace(push, "${PUSH_FAILS:-0}", "1", 1)))
	g.put(map[string]string{"a.txt": "fine\n"})
	g.git("add", "-A")
	g.expect("every hook skipped", nil, "pre-commit", false, "prek ran no hook", "words", "no files to check")

	g.put(config(words + ", " + strings.Replace(push, "${PUSH_FAILS:-0}", "1", 1)))
	g.git("add", "-A")
	g.git("commit", "--no-verify", "-m", "push hook fails")
	g.expect("the pre-push hook fails", nil, "pre-push", false)
}

// A configuration both tools can read runs with whichever is installed, and
// fails when neither is.
func TestE2E_PreCommitConfigurationRunsWithEitherTool(t *testing.T) {
	t.Parallel()
	g := managed(t, map[string]string{
		"a.txt":                   "fine\n",
		".pre-commit-config.yaml": "repos:\n- repo: local\n  hooks:\n  - {id: words, name: words, language: system, entry: cat, files: txt$}\n",
	})
	// Only what the gate itself needs: git, and the shell's own tools.
	bare := t.TempDir()
	for _, tool := range []string{"git", "sh", "grep", "cat", "mktemp", "rm"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bare, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// 78: the machine lacks something, and the change was not judged.
	if out, code := g.wardenEnv([]string{"PATH=" + bare}, "run", "pre-commit"); code != 78 || !strings.Contains(out, "neither prek nor pre-commit is installed") {
		t.Errorf("neither tool: exit %d, want 78\n%s", code, out)
	}
	for _, tool := range []string{"prek", "pre-commit"} {
		t.Run(tool, func(t *testing.T) {
			hookTool(t, tool)
			path, err := exec.LookPath(tool)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
				t.Fatal(err)
			}
			// pre-commit's release file finds its Python on the PATH.
			if python, err := exec.LookPath("python3"); err == nil && tool == "pre-commit" {
				if err := os.Symlink(python, filepath.Join(dir, "python3")); err != nil {
					t.Fatal(err)
				}
			}
			sub := *g
			sub.t = t
			sub.expect("only "+tool, []string{"PATH=" + dir + ":" + bare}, "pre-commit", true)
			sub.expect("only "+tool+", skipped", []string{"PATH=" + dir + ":" + bare, "SKIP=words"}, "pre-commit", true)
		})
	}
}

// #566: a passing gate says which hooks ran and which were skipped, in the
// tool's words. The note says neither: a hook could have printed them.
func TestE2E_APassSaysWhichHooksRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, file, config, step string }{
		{"lefthook", "lefthook.yml", "pre-commit: &h\n  jobs:\n    - {name: words, run: 'true'}\n    - {name: go-only, glob: '*.go', run: 'true {staged_files}'}\npre-push: *h\n", "lefthook-pre-push"},
		{"prek", ".pre-commit-config.yaml", hooksYAML, "pre-push-hooks"},
		{"pre-commit", ".pre-commit-config.yaml", hooksYAML, "pre-push-hooks"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			hookTool(t, tc.tool)
			g := managed(t, map[string]string{tc.file: tc.config, "a.txt": "a\n"})
			if out, code := g.warden("init", "--pin", "v0.53.0"); code != 0 {
				t.Fatalf("init: %s", out)
			}
			path, err := exec.LookPath(tc.tool)
			if err != nil {
				t.Fatal(err)
			}
			// Only this tool, so that prek does not stand in for pre-commit.
			dir := t.TempDir()
			if err := os.Symlink(path, filepath.Join(dir, tc.tool)); err != nil {
				t.Fatal(err)
			}
			env := []string{"PATH=" + dir + ":/usr/bin:/bin"}
			g.expect("a pass", env, "pre-push", true, tc.step+": the tool reports 1 hook run (words) and 1 skipped (go-only)")
			note, err := exec.Command("git", "-C", g.dir, "notes", "--ref=warden", "show", "HEAD").CombinedOutput()
			if err != nil {
				t.Fatalf("no note: %s", note)
			}
			if strings.Contains(string(note), "go-only") || strings.Contains(string(note), "the tool reports") {
				t.Errorf("the note repeats what the tool printed:\n%s", note)
			}
		})
	}
}

const hooksYAML = `repos:
- repo: local
  hooks:
  - {id: words, name: words, language: system, entry: "true", files: "[.]txt$", stages: [pre-push]}
  - {id: go-only, name: go-only, language: system, entry: "true", files: "[.]go$", stages: [pre-push]}
`
