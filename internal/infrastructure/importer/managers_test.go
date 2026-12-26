package importer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// importCase is one repository: what import takes over, as the steps of each
// hook, and what it must say about the rest.
type importCase struct {
	files     map[string]string
	preCommit string
	prePush   string
	notes     []string
}

func (tc importCase) check(t *testing.T, root string) domain.Config {
	t.Helper()
	cfg, notes, err := Detect(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := domain.JoinSteps(cfg.Steps["pre_commit"]); got != tc.preCommit {
		t.Errorf("pre_commit = %q, want %q", got, tc.preCommit)
	}
	if got := domain.JoinSteps(cfg.Steps["pre_push"]); got != tc.prePush {
		t.Errorf("pre_push = %q, want %q", got, tc.prePush)
	}
	all := strings.Join(notes, "\n")
	for _, want := range tc.notes {
		if !strings.Contains(all, want) {
			t.Errorf("no note says %q:\n%s", want, all)
		}
	}
	// No step is listed without the command that performs it.
	for _, steps := range cfg.Steps {
		for _, s := range steps {
			if !s.IsBuiltin() || s == domain.StepLint || s == domain.StepTest {
				if cfg.Commands[string(s)] == "" {
					t.Errorf("step %s has no command, so it would pass without checking anything", s)
				}
			}
		}
	}
	return cfg
}

func runImportCases(t *testing.T, cases map[string]importCase) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for path, body := range tc.files {
				writeFile(t, root, path, body)
			}
			tc.check(t, root)
		})
	}
}

const lhJob = "pre-commit:\n  jobs:\n    - run: make x\n"

func TestDetect_LefthookForms(t *testing.T) {
	taken := importCase{preCommit: "lefthook-pre-commit", prePush: "rebase, lefthook-pre-commit"}
	with := func(files map[string]string, notes ...string) importCase {
		tc := taken
		tc.files, tc.notes = files, notes
		return tc
	}
	refused := func(body string, notes ...string) importCase {
		return importCase{files: map[string]string{"lefthook.yml": body}, notes: append(notes, "not taken over: lefthook")}
	}
	runImportCases(t, map[string]importCase{
		"jobs":        with(map[string]string{"lefthook.yml": lhJob}),
		"commands":    with(map[string]string{"lefthook.yaml": "pre-commit:\n  commands:\n    golangci:\n      run: golangci-lint run {staged_files}\n"}),
		"scripts":     with(map[string]string{".lefthook.yml": "pre-commit:\n  scripts:\n    check.sh:\n      runner: bash\n"}),
		"config dir":  with(map[string]string{".config/lefthook.yml": lhJob}),
		"toml":        with(map[string]string{"lefthook.toml": "[[pre-commit.jobs]]\nrun = \"make x\"\n"}),
		"json":        with(map[string]string{"lefthook.json": `{"pre-commit":{"jobs":[{"run":"make x"}]}}`}),
		"extends":     with(map[string]string{"lefthook.yml": "extends: [more/*.yml]\n", "more/a.yml": lhJob}),
		"skip merges": with(map[string]string{"lefthook.yml": "pre-commit:\n  skip: [merge, rebase]\n  jobs:\n    - run: make x\n"}),
		"beside a Makefile": {
			files:     map[string]string{"Makefile": "lint:\n\tx\ntest:\n\ty\n", "lefthook.yml": lhJob},
			preCommit: "lint, lefthook-pre-commit", prePush: "rebase, lint, lefthook-pre-commit, test",
		},
		"both hooks, one other": {
			files:     map[string]string{"lefthook.yml": lhJob + "pre-push:\n  jobs:\n    - run: make y\ncommit-msg:\n  jobs:\n    - run: z {1}\n"},
			preCommit: "lefthook-pre-commit", prePush: "rebase, lefthook-pre-commit, lefthook-pre-push",
			notes: []string{"commit-msg"},
		},
		"one hook refused, the other taken": {
			files:     map[string]string{"lefthook.yml": lhJob + "pre-push:\n  jobs:\n    - name: refs\n      run: cat\n      use_stdin: true\n"},
			preCommit: "lefthook-pre-commit", prePush: "rebase, lefthook-pre-commit",
			notes: []string{"not taken over: lefthook pre-push", "refs", "use_stdin"},
		},
		"staged files only": with(map[string]string{"lefthook.yml": "pre-commit:\n  jobs:\n    - name: secrets\n      run: gitleaks git --staged\n"},
			"secrets", "at pre-push nothing is staged"),
		"local file":      with(map[string]string{"lefthook.yml": lhJob, "lefthook-local.yml": "pre-push:\n  jobs:\n    - run: x\n"}, "lefthook-local.yml"),
		"remotes":         refused("remotes:\n  - git_url: https://example.test/x\n"+lhJob, "remotes"),
		"extends outside": refused("extends: [../other.yml]\n"+lhJob, "../other.yml"),
		"extends missing": refused("extends: [gone.yml]\n"+lhJob, "gone.yml"),
		"branch on the hook": refused("pre-commit:\n  only:\n    - ref: main\n  jobs:\n    - run: x\n",
			"depends on the branch"),
		"branch on a nested job": refused("pre-commit:\n  jobs:\n    - group:\n        jobs:\n          - name: deep\n            run: x\n            skip:\n              - ref: dev\n",
			"deep", "depends on the branch"),
		"condition by command": refused("pre-commit:\n  jobs:\n    - name: maybe\n      run: x\n      skip:\n        - run: test -n \"$CI\"\n", "maybe"),
		"switched off":         refused("pre-commit:\n  skip: true\n  jobs:\n    - run: x\n", "switched off"),
		"git's arguments":      refused("pre-push:\n  jobs:\n    - name: remote\n      run: check {1}\n", "remote", "{1}"),
		"unreadable":           refused("pre-commit: [[[", "cannot be read"),
		"two files":            {files: map[string]string{"lefthook.yml": lhJob, ".lefthook.toml": "x = 1\n"}, notes: []string{"not taken over: lefthook", ".lefthook.toml"}},
	})
}

const prekHook = "[[repos]]\nrepo = \"local\"\nhooks = [{ id = \"h\", name = \"h\", language = \"system\", entry = \"make x\" }]\n"

func TestDetect_PrekForms(t *testing.T) {
	taken := importCase{preCommit: "prek-pre-commit", prePush: "rebase, prek-pre-commit"}
	with := func(files map[string]string, notes ...string) importCase {
		tc := taken
		tc.files, tc.notes = files, notes
		return tc
	}
	hook := func(extra string) string { return strings.Replace(prekHook, " }", ", "+extra+" }", 1) }
	runImportCases(t, map[string]importCase{
		"prek.toml": with(map[string]string{"prek.toml": prekHook}),
		"pyproject": with(map[string]string{"pyproject.toml": strings.ReplaceAll(prekHook, "[[repos]]", "[[tool.prek.repos]]")}),
		"cargo":     with(map[string]string{"Cargo.toml": strings.ReplaceAll(prekHook, "[[repos]]", "[[package.metadata.prek.repos]]")}),
		"workspace": with(map[string]string{"Cargo.toml": strings.ReplaceAll(prekHook, "[[repos]]", "[[workspace.metadata.prek.repos]]")}),
		"prek.toml wins": with(map[string]string{"prek.toml": prekHook, ".pre-commit-config.yaml": "repos:\n- repo: local\n  hooks:\n  - {id: other}\n"},
			"prek reads prek.toml and ignores .pre-commit-config.yaml"),
		"yaml only prek can read": with(map[string]string{".pre-commit-config.yaml": "repos:\n- repo: builtin\n  hooks:\n  - id: trailing-whitespace\n"}),
		"yaml for either tool": {
			files:     map[string]string{".pre-commit-config.yaml": "repos:\n- repo: https://example.test/x\n  rev: v1\n  hooks:\n  - id: a\n  - {id: b, stages: [push]}\n"},
			preCommit: "pre-commit-hooks", prePush: "rebase, pre-commit-hooks, pre-push-hooks",
		},
		"installed for both hooks": {
			files:     map[string]string{"prek.toml": "default_install_hook_types = [\"pre-commit\", \"pre-push\"]\n" + prekHook},
			preCommit: "prek-pre-commit", prePush: "rebase, prek-pre-commit, prek-pre-push",
		},
		"pre-push only": {
			files:     map[string]string{"prek.toml": hook(`stages = ["pre-push"]`)},
			preCommit: "credentials", prePush: "rebase, prek-pre-push",
		},
		"another stage": {
			files: map[string]string{"prek.toml": hook(`stages = ["commit-msg"]`)},
			notes: []string{"not taken over: prek", "h (commit-msg)"},
		},
		"unreadable": {files: map[string]string{"prek.toml": "repos = ["}, notes: []string{"not taken over: prek.toml", "cannot be read"}},
	})
}

// A hook that looks at staged files has nothing to look at when a push is
// gated. It may not back security-scan, which would pass without a scan.
func TestDetect_StagedOnlyScannersAreNoSecurityScan(t *testing.T) {
	for _, id := range []string{"gitleaks", "gitleaks-docker", "gitleaks-system", "trufflehog"} {
		importCase{
			preCommit: "pre-commit-hooks", prePush: "rebase, pre-commit-hooks",
			notes: []string{id, "at pre-push nothing is staged", "security-scan"},
		}.check(t, func() string {
			root := t.TempDir()
			writeFile(t, root, ".pre-commit-config.yaml", "repos:\n- repo: https://example.test/x\n  rev: v1\n  hooks:\n  - id: "+id+"\n")
			return root
		}())
	}
}

// lint and test stay out of the file when nothing names their command, and the
// note holds the lines to add (#558).
func TestDetect_MissingLintIsLeftOutAndExplained(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "prek.toml", prekHook)
	cfg := importCase{
		preCommit: "prek-pre-commit", prePush: "rebase, prek-pre-commit",
		notes: []string{`  lint: "<your lint command>"`, `  test: "<your test command>"`, "standard", "strict", "steps.pre_push"},
	}.check(t, root)
	for _, name := range []string{"lint", "test"} {
		if _, ok := cfg.Commands[name]; ok {
			t.Errorf("an empty %s command was written", name)
		}
	}
	if !slices.Contains(cfg.Writes, "prek-pre-commit") {
		t.Errorf("writes = %v: a hook may change files", cfg.Writes)
	}
}

// Real files of public projects, read and never run. What to expect was
// written by hand from each file.
func TestDetect_PublicConfigurations(t *testing.T) {
	lh := importCase{preCommit: "lefthook-pre-commit", prePush: "rebase, lefthook-pre-commit", notes: []string{"lefthook.yml"}}
	pk := importCase{preCommit: "prek-pre-commit", prePush: "rebase, prek-pre-commit"}
	cases := map[string]importCase{
		"ublacklist":     lh,
		"mcp-ui":         lh,
		"seaport":        lh,
		"cc-safety-net":  {preCommit: lh.preCommit, prePush: lh.prePush + ", lefthook-pre-push"},
		"momo":           pk,
		"prince":         pk,
		"gitlabform":     {preCommit: pk.preCommit, prePush: pk.prePush, notes: []string{"commitizen (commit-msg)"}},
		"pdf-compressor": {preCommit: pk.preCommit, prePush: pk.prePush, notes: []string{"pyproject.toml"}},
	}
	dirs, err := os.ReadDir(filepath.Join("testdata", "public"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		tc, ok := cases[d.Name()]
		if !ok {
			t.Errorf("%s has no expectation", d.Name())
			continue
		}
		delete(cases, d.Name())
		t.Run(d.Name(), func(t *testing.T) { tc.check(t, filepath.Join("testdata", "public", d.Name())) })
	}
	for name := range cases {
		t.Errorf("%s is missing from testdata", name)
	}
}
