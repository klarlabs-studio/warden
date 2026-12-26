package importer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"go.klarlabs.de/warden/internal/domain"
)

// A hook manager's configuration is not translated into warden's steps. The
// manager runs its own hooks, as one step per Git hook (#558): filters, groups,
// templates and tool environments are its business, and a translation that
// missed one would drop a check without anybody noticing.

// notTaken starts every note about something import leaves out.
const notTaken = "not taken over: "

// addTool records a manager's step for hook. Hooks may change files, so the
// step is listed as a writer and nothing runs beside it.
func (c *collector) addTool(hook domain.Hook, step domain.StepName, command, note string) {
	c.commands[string(step)] = command
	c.tools[hook] = append(c.tools[hook], step)
	c.notes = append(c.notes, note)
}

func (c *collector) skip(what, why string) {
	c.notes = append(c.notes, notTaken+what+": "+why)
}

// readTree reads a YAML, JSON or TOML file into maps and lists.
func readTree(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	tree := map[string]any{}
	if filepath.Ext(path) == ".toml" {
		err = toml.Unmarshal(data, &tree)
	} else {
		err = yaml.Unmarshal(data, &tree) // JSON is YAML
	}
	return tree, err
}

// decode turns a tree into a typed value.
func decode(tree, into any) error {
	data, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// allFilesNote says what changes when a manager's hooks run in the gate.
const allFilesNote = "; it runs on all files, not only the staged ones, and fails when every hook was skipped. warden cannot see a hook that runs and checks nothing"

// stagedOnlyNote names hooks that look at staged files by themselves.
func (c *collector) stagedOnlyNote(tool string, names []string) {
	if len(names) > 0 {
		c.notes = append(c.notes, tool+": "+strings.Join(names, ", ")+" looks only at staged files. It works at pre-commit, but at pre-push nothing is staged and it checks nothing")
	}
}

// guarded is a manager's run that cannot pass without having run a hook.
// Managers exit 0 when they skipped everything. ran matches the line of a hook
// that ran, skipped the line of one that did not, as extended regular
// expressions. A hook that changed a file fails too, like in the Husky step:
// the change stays in the worktree, and the commit would not have it.
//
// The manager's output is printed after it ended, because its exit status and
// its words are both needed.
func guarded(run, tool, ran, skipped string) string {
	return `warden_tree=$(git write-tree) && warden_log=$(mktemp) || exit 1
trap 'rm -f "$warden_log"' EXIT
` + run + ` >"$warden_log" 2>&1
warden_rc=$?
cat "$warden_log"
[ "$warden_rc" -eq 0 ] || exit "$warden_rc"
grep -Eq '` + ran + `' "$warden_log" || {
  {
    echo 'warden: ` + tool + ` ran no hook, so nothing was checked. Skipped:'
    grep -E '` + skipped + `' "$warden_log" || echo '  (no hook is set up for this step)'
    echo 'If no file in this repository matches a hook, change its filter or remove it. If it is switched off, switch it on. Or take this step out of .warden.yaml.'
  } >&2
  exit 1
}
git diff --quiet -- && [ "$(git write-tree)" = "$warden_tree" ] || {
  echo 'warden: a hook of ` + tool + ` changed files; run it in your checkout and stage the result before retrying' >&2
  exit 1
}`
}
