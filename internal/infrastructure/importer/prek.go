package importer

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// hookFile is the part of a pre-commit or prek configuration import reads. The
// two tools share the format; prek adds TOML, manifests and hooks of its own.
type hookFile struct {
	DefaultStages []string `json:"default_stages"`
	InstallTypes  []string `json:"default_install_hook_types"`
	Repos         []struct {
		Repo  string      `json:"repo"`
		Hooks []hookEntry `json:"hooks"`
	} `json:"repos"`
}

type hookEntry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Entry    string   `json:"entry"`
	Language string   `json:"language"`
	Args     []any    `json:"args"`
	Stages   []string `json:"stages"`
	// Files and Exclude are a pattern; prek also reads a map of globs.
	Files   any `json:"files"`
	Exclude any `json:"exclude"`
}

// securityHooks are the hook ids that mean "this repo already scans for secrets
// or vulnerabilities", so warden can back its security-scan step with the check
// the repo already trusts rather than inventing one. File hygiene such as
// check-added-large-files is not among them.
var securityHooks = map[string]bool{
	"detect-secrets":     true,
	"detect-private-key": true,
	"bandit":             true,
	"semgrep":            true,
	"trivy":              true,
}

// stagedOnlyHooks look at staged or new files whatever they are told, so at
// pre-push they pass without a scan. They may not back security-scan.
var stagedOnlyHooks = map[string]bool{
	"gitleaks":        true,
	"gitleaks-docker": true,
	"gitleaks-system": true,
	"trufflehog":      true,
}

// hookSource is a file that may hold the configuration, in the order prek
// reads them.
type hookSource struct {
	file string
	path []string
	// prek: only prek reads this file.
	prek bool
}

var hookSources = []hookSource{
	{file: "prek.toml", prek: true},
	{file: ".pre-commit-config.yaml"},
	{file: ".pre-commit-config.yml"},
	{file: "pyproject.toml", path: []string{"tool", "prek"}, prek: true},
	{file: "Cargo.toml", path: []string{"package", "metadata", "prek"}, prek: true},
	{file: "Cargo.toml", path: []string{"workspace", "metadata", "prek"}, prek: true},
}

// fromHookFile gives the hooks of pre-commit or prek a step per Git hook.
func (c *collector) fromHookFile(root string) {
	used := ""
	for _, src := range hookSources {
		if !exists(filepath.Join(root, src.file)) {
			continue
		}
		if used != "" {
			if src.path == nil {
				c.skip(src.file, "prek reads "+used+" and ignores "+src.file)
			}
			continue
		}
		tree, err := readTree(filepath.Join(root, src.file))
		if err != nil {
			if src.path == nil { // a manifest is somebody else's file
				c.skip(src.file, "it cannot be read: "+err.Error())
				used = src.file
			}
			continue
		}
		var table any = tree
		for _, key := range src.path {
			m, _ := table.(map[string]any)
			table = m[key]
		}
		if table == nil {
			continue
		}
		used = src.file
		var hf hookFile
		if err := decode(table, &hf); err != nil {
			c.skip(src.file, "it cannot be read: "+err.Error())
			continue
		}
		c.fromHooks(hf, src)
	}
}

func (c *collector) fromHooks(hf hookFile, src hookSource) {
	tool, names := "pre-commit or prek", [2]domain.StepName{"pre-commit-hooks", "pre-push-hooks"}
	prekOnly := src.prek
	counts := map[domain.Hook]int{}
	var other, blind []string
	security := ""
	for _, repo := range hf.Repos {
		prekOnly = prekOnly || repo.Repo == "builtin"
		for i := range repo.Hooks {
			h := &repo.Hooks[i]
			if h.ID == "" {
				continue
			}
			prekOnly = prekOnly || isMap(h.Files) || isMap(h.Exclude)
			stages := h.stages(hf.DefaultStages)
			preCommit := len(stages) == 0 || slices.Contains(stages, "pre-commit")
			prePush := slices.Contains(stages, "pre-push") || len(stages) == 0 && slices.Contains(hf.InstallTypes, "pre-push")
			if preCommit {
				counts[domain.PreCommit]++
				if stagedOnlyHooks[h.ID] || stagedOnly.MatchString(h.command()) {
					blind = append(blind, h.ID)
				} else if security == "" && securityHooks[h.ID] {
					security = h.ID
				}
			}
			if prePush {
				counts[domain.PrePush]++
			}
			if !preCommit && !prePush {
				other = append(other, h.ID+" ("+strings.Join(stages, ", ")+")")
				continue
			}
			// A local system hook runs a plain command, so warden can run it
			// directly. Tests are the case worth lifting out: they are the one
			// thing people put in pre-commit that warden wants as its own step.
			if strings.EqualFold(repo.Repo, "local") && strings.EqualFold(h.Language, "system") && looksLikeTest(h.ID, h.Name) {
				c.setCommand("test", h.command(), src.file+": test <- local hook '"+h.ID+"'")
			}
		}
	}
	if prekOnly {
		tool, names = "prek", [2]domain.StepName{"prek-pre-commit", "prek-pre-push"}
	}
	for i, hook := range []domain.Hook{domain.PreCommit, domain.PrePush} {
		if counts[hook] > 0 {
			c.addTool(hook, names[i], hookCommand(prekOnly, hook, ""),
				src.file+": "+string(names[i])+" <- "+tool+" runs its own "+strconv.Itoa(counts[hook])+" hooks"+allFilesNote)
		}
	}
	if security != "" {
		c.setCommand(string(stepSecurityScan), hookCommand(prekOnly, domain.PreCommit, security),
			src.file+": security-scan <- hook '"+security+"'")
	}
	c.stagedOnlyNote(src.file, blind)
	if len(blind) > 0 && security == "" {
		c.notes = append(c.notes, src.file+": security-scan is not backed by "+strings.Join(blind, ", ")+", because it would pass without a scan")
	}
	if len(other) > 0 {
		c.skip(tool+" hooks of other stages", strings.Join(other, ", ")+"; warden gates only pre-commit and pre-push")
	}
}

// stages are the Git hooks h runs at, by their current names. None means all.
func (h *hookEntry) stages(defaults []string) []string {
	stages := h.Stages
	if len(stages) == 0 {
		stages = defaults
	}
	out := make([]string, 0, len(stages))
	for _, s := range stages {
		switch s {
		case "commit", "push", "merge-commit":
			s = "pre-" + s
		}
		out = append(out, s)
	}
	return out
}

func (h *hookEntry) command() string {
	words := []string{h.Entry}
	for _, a := range h.Args {
		words = append(words, fmt.Sprint(a))
	}
	return strings.TrimSpace(strings.Join(words, " "))
}

func isMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

// hookCommand runs the hooks of one stage, or only the hook with id. The
// machine that runs the gate decides between prek and pre-commit when either
// can read the file.
func hookCommand(prekOnly bool, hook domain.Hook, id string) string {
	tool, pick := "prek", "set -- prek"
	if !prekOnly {
		// Without either, pre-commit is called all the same: the shell's "command
		// not found" is what tells a missing tool from a failed check.
		tool, pick = "pre-commit or prek", `set -- pre-commit
if command -v prek >/dev/null 2>&1; then set -- prek
elif ! command -v pre-commit >/dev/null 2>&1; then echo 'warden: neither prek nor pre-commit is installed' >&2
fi`
	}
	run := `unset SKIP PREK_SKIP PREK_QUIET PREK_ALLOW_NO_CONFIG PRE_COMMIT_ALLOW_NO_CONFIG PREK_HOOK_STAGE
` + pick + `
"$@" run --all-files --hook-stage ` + string(hook)
	if id != "" {
		run += " " + id
	}
	return guarded(run+" --color never", tool, "Passed$", "Skipped$")
}

// looksLikeTest reports whether a pre-commit hook's id or name reads as a test
// runner. Kept deliberately narrow: a false positive here silently reassigns
// someone's linter to warden's test step.
func looksLikeTest(id, name string) bool {
	for _, s := range []string{id, name} {
		l := strings.ToLower(s)
		if l == "test" || l == "tests" ||
			strings.HasPrefix(l, "test-") || strings.HasPrefix(l, "unit-test") ||
			strings.Contains(l, "pytest") || strings.Contains(l, "go-test") {
			return true
		}
	}
	return false
}
