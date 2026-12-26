package importer

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// lefthookNames are the main files Lefthook looks for, with every extension it
// reads.
var (
	lefthookNames      = []string{"lefthook", ".lefthook", ".config/lefthook"}
	lefthookExtensions = []string{".yml", ".yaml", ".json", ".jsonc", ".toml"}
	// lefthookOther are Git hooks a configuration may hold and import does not
	// take over.
	lefthookOther = []string{"commit-msg", "prepare-commit-msg", "post-commit", "post-merge", "post-checkout",
		"post-rewrite", "pre-rebase", "pre-merge-commit", "pre-auto-gc", "applypatch-msg", "pre-applypatch", "post-applypatch"}
)

// lefthookCommand runs one Git hook of Lefthook.
//
//   - --no-auto-install: without it Lefthook puts its own hooks in place of
//     warden's.
//   - --skip-lfs: Lefthook runs Git LFS itself, which would upload files before
//     the gate has passed.
//   - --all-files: nothing is staged when a push is gated.
//   - The variables undo what a user's environment may switch off or silence.
func lefthookCommand(hook domain.Hook) string {
	return guarded(`unset LEFTHOOK_EXCLUDE LEFTHOOK_CONFIG LEFTHOOK_QUIET
LEFTHOOK=1 LEFTHOOK_OUTPUT=meta,summary,empty_summary,success,failure,execution,execution_out,execution_info,skips \
PATH="node_modules/.bin:$PATH" lefthook run `+string(hook)+` --all-files --no-auto-install --skip-lfs --colors off`,
		"Lefthook", "^✓ ", `^│ .* \(skip\) |^ +○ `)
}

// fromLefthook gives each of Lefthook's pre-commit and pre-push hooks a step.
// A hook is left out whole when a part of it would be missing or behave
// differently in warden's worktree.
func (c *collector) fromLefthook(root string) {
	var found, local []string
	for _, name := range lefthookNames {
		for _, ext := range lefthookExtensions {
			if exists(filepath.Join(root, name+ext)) {
				found = append(found, name+ext)
			}
			if exists(filepath.Join(root, name+"-local"+ext)) {
				local = append(local, name+"-local"+ext)
			}
		}
	}
	if len(local) > 0 {
		c.skip(strings.Join(local, ", "), "personal settings; they apply in the gate only if they are committed")
	}
	switch {
	case len(found) == 0:
		return
	case len(found) > 1:
		c.skip("lefthook", "there is more than one file ("+strings.Join(found, ", ")+"), and Lefthook reads only one of them")
		return
	}
	trees, err := lefthookTrees(root, found[0], 0)
	if err != nil {
		c.skip("lefthook", err.Error())
		return
	}
	for _, hook := range []domain.Hook{domain.PreCommit, domain.PrePush} {
		c.fromLefthookHook(hook, found[0], trees)
	}
	for _, name := range lefthookOther {
		if slices.ContainsFunc(trees, func(t map[string]any) bool { return t[name] != nil }) {
			c.skip("lefthook "+name, "warden gates only pre-commit and pre-push")
		}
	}
}

// lefthookTrees reads a file and the ones it extends.
func lefthookTrees(root, file string, depth int) ([]map[string]any, error) {
	tree, err := readTree(filepath.Join(root, file))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w", file, err)
	}
	if tree["remotes"] != nil {
		return nil, fmt.Errorf("%s has `remotes`: hooks from another repository, which Lefthook leaves out without an error when they were not downloaded", file)
	}
	trees := []map[string]any{tree}
	extends := list(tree["extends"])
	if len(extends) > 0 && depth == 5 {
		return nil, fmt.Errorf("%s extends too many files in a row", file)
	}
	for _, e := range extends {
		pattern := fmt.Sprint(e)
		if !filepath.IsLocal(pattern) {
			return nil, fmt.Errorf("%s extends %s, which is outside the repository", file, pattern)
		}
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(matches) == 0 {
			return nil, fmt.Errorf("%s extends %s, which does not exist", file, pattern)
		}
		for _, m := range matches {
			rel, err := filepath.Rel(root, m)
			if err != nil {
				return nil, err
			}
			more, err := lefthookTrees(root, rel, depth+1)
			if err != nil {
				return nil, err
			}
			trees = append(trees, more...)
		}
	}
	return trees, nil
}

func (c *collector) fromLefthookHook(hook domain.Hook, file string, trees []map[string]any) {
	scan := lefthookScan{hook: hook}
	for _, tree := range trees {
		if body, ok := tree[string(hook)].(map[string]any); ok {
			scan.node(string(hook), body)
			scan.off = scan.off || body["skip"] == true
		}
	}
	what := "lefthook " + string(hook)
	switch {
	case scan.jobs == 0:
	case scan.off:
		c.skip(what, "it is switched off (`skip: true`)")
	case len(scan.problems) > 0:
		c.skip(what, "none of its "+fmt.Sprint(scan.jobs)+" jobs run in the gate, because "+strings.Join(scan.problems, "; "))
	default:
		step := domain.StepName("lefthook-" + string(hook))
		c.addTool(hook, step, lefthookCommand(hook),
			fmt.Sprintf("%s: %s <- Lefthook runs its own %d jobs%s", file, step, scan.jobs, allFilesNote))
		if hook == domain.PreCommit {
			c.stagedOnlyNote(file, scan.stagedOnly)
		}
	}
}

// lefthookScan collects what keeps a hook from being taken over.
type lefthookScan struct {
	hook       domain.Hook
	jobs       int
	off        bool
	problems   []string
	stagedOnly []string
}

var (
	gitArgument = regexp.MustCompile(`\{\d+\}`)
	stagedOnly  = regexp.MustCompile(`--(staged|cached)\b`)
)

// node reads a hook, a group or a job, and everything below it.
func (s *lefthookScan) node(name string, n map[string]any) {
	s.conditions(name, n)
	run := fmt.Sprint(n["run"], " ", n["args"])
	if n["run"] != nil || n["script"] != nil {
		s.jobs++
	}
	if stagedOnly.MatchString(run) {
		s.stagedOnly = append(s.stagedOnly, name)
	}
	if s.hook == domain.PrePush {
		if n["use_stdin"] == true {
			s.problems = append(s.problems, name+" reads the pushed refs (`use_stdin`), which a step does not get")
		}
		if arg := gitArgument.FindString(run); arg != "" {
			s.problems = append(s.problems, name+" uses Git's argument "+arg+", which a step does not get")
		}
	}
	for i, j := range list(n["jobs"]) {
		job, ok := j.(map[string]any)
		if !ok {
			continue
		}
		title, _ := job["name"].(string)
		if title == "" {
			title = fmt.Sprintf("job %d of %s", i+1, name)
		}
		s.node(title, job)
		if group, ok := job["group"].(map[string]any); ok {
			s.node(title, group)
		}
	}
	for _, kind := range []string{"commands", "scripts"} {
		entries, _ := n[kind].(map[string]any)
		for _, title := range slices.Sorted(maps.Keys(entries)) {
			entry, _ := entries[title].(map[string]any)
			if kind == "scripts" {
				s.jobs++
			}
			s.node(title, entry)
		}
	}
}

// conditions finds `only` and `skip` rules that can answer differently in
// warden's worktree, which is on no branch and in no merge.
func (s *lefthookScan) conditions(name string, n map[string]any) {
	for _, key := range []string{"only", "skip"} {
		rules := list(n[key])
		if one, ok := n[key].(string); ok {
			rules = []any{one}
		}
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			switch {
			case rule["ref"] != nil:
				s.problems = append(s.problems, fmt.Sprintf("%s depends on the branch (`%s: ref`), and the gate runs on none", name, key))
			case rule != nil:
				s.problems = append(s.problems, fmt.Sprintf("%s depends on a command (`%s: run`), which may answer differently in the gate", name, key))
			case key == "only":
				s.problems = append(s.problems, fmt.Sprintf("%s runs only during a %v, and the gate is never in one", name, r))
			}
		}
	}
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}
