package toolchain

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// operatorScopes are the git config scopes that belong to the operator, not
// the repository: the system and global files, and config given on the
// command line or in the environment (GIT_CONFIG_COUNT, GIT_CONFIG_PARAMETERS),
// which reaches every git warden runs. The repository's own scopes (local,
// worktree) are the tree's.
var operatorScopes = []string{"system", "global", "command"}

// stepVariables are the WARDEN_* variables warden sets for a step. They
// describe the run (its branch, its diff, what vouched for its source), not
// the machine, so they are no part of the operator's configuration.
var stepVariables = []string{"WARDEN_BRANCH", "WARDEN_CHANGED_FILES", "WARDEN_FILES_TOUCHED", "WARDEN_HOOK", "WARDEN_LINES_CHANGED",
	// Where warden keeps its key, allowlist and machine id: a location, not
	// a setting. A hermetic run (CI, Kiln, a test) gets a fresh one every
	// time, and the signer is bound by the record digest anyway.
	"WARDEN_CONFIG_DIR"}

// OperatorConfig is the digest of the operator's configuration outside the
// tree that can change what a step checks (ADR 0013 §2): git config at the
// operator's scopes, since the runner checks each worktree out with git and
// settings such as core.autocrlf, core.symlinks or a filter driver change
// the bytes a step sees; and every WARDEN_* override in the environment but
// the step's own variables. Only the digest is kept.
//
// It fails closed: if git's configuration cannot be listed, there is no
// digest, and no fingerprint is computed from a guess.
func (Prober) OperatorConfig() (string, error) {
	cmd := exec.Command("git", "config", "--list", "--show-scope", "-z")
	cmd.Dir = os.TempDir()
	cmd.Env = git.ScrubHookEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("list the operator's git configuration: %w", err)
	}
	doc := struct {
		Version int      `json:"version"`
		Git     []string `json:"git"`
		Env     []string `json:"env"`
	}{Version: 1, Git: operatorGitEntries(out), Env: operatorEnv(os.Environ())}
	body, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body)), nil
}

// operatorGitEntries reads `git config --list --show-scope -z` output, which
// alternates a scope and a "key\nvalue" entry, and keeps the operator's
// scopes, sorted.
func operatorGitEntries(out []byte) []string {
	fields := strings.Split(string(out), "\x00")
	var entries []string
	for i := 0; i+1 < len(fields); i += 2 {
		if slices.Contains(operatorScopes, fields[i]) {
			entries = append(entries, fields[i]+"\t"+fields[i+1])
		}
	}
	slices.Sort(entries)
	return entries
}

// operatorEnv is the WARDEN_* variables of environ, less the step's own,
// sorted. An empty value counts as unset.
func operatorEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "WARDEN_") || v == "" || slices.Contains(stepVariables, k) || strings.HasPrefix(k, "WARDEN_SOURCE_") {
			continue
		}
		out = append(out, kv)
	}
	slices.Sort(out)
	return out
}
