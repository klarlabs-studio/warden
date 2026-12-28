package git

import (
	"fmt"
	"path/filepath"
	"strings"
)

// HookPaths asks Git for both its default shared hook directory and the path
// it will actually consult. --git-path honors core.hooksPath, including config
// inherited from global, conditional, command, and worktree scopes.
func (r *Repo) HookPaths() (expected, effective string, err error) {
	common, err := r.run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	effective, err = r.run("rev-parse", "--path-format=absolute", "--git-path", "hooks")
	if err != nil {
		return "", "", err
	}
	return filepath.Join(common, "hooks"), filepath.Clean(effective), nil
}

// PushURL is the URL git hands a pre-push hook for remote: its push URL with
// insteadOf and pushInsteadOf applied. A remote with several is named by its
// first.
func (r *Repo) PushURL(remote string) (string, error) {
	if err := refuseOption(remote); err != nil {
		return "", err
	}
	return r.run("remote", "get-url", "--push", "--", remote)
}

// PushTarget is where a push of branch goes: what the push names, or else what
// git's settings say, as git resolves them. Without a branch nobody knows, and
// it is empty.
func (r *Repo) PushTarget(branch, named string) string {
	if named != "" {
		return named
	}
	if branch == "" {
		return ""
	}
	if set, err := r.run("for-each-ref", "--format=%(push:remotename)", "refs/heads/"+branch); err == nil && strings.TrimSpace(set) != "" {
		return strings.TrimSpace(set)
	}
	if all, err := r.run("remote"); err == nil {
		if names := strings.Fields(all); len(names) == 1 {
			return names[0]
		}
	}
	return "origin"
}

// SameHookPath accepts aliases of an existing directory, but never treats a
// failed resolution as proof that two different paths name the same place.
func SameHookPath(expected, effective string) bool {
	if filepath.Clean(expected) == filepath.Clean(effective) {
		return true
	}
	a, errA := filepath.EvalSymlinks(expected)
	b, errB := filepath.EvalSymlinks(effective)
	return errA == nil && errB == nil && a == b
}

func HookPathConflict(expected, effective string) string {
	return fmt.Sprintf("Git uses hooks at %q, but Warden installs at %q; review core.hooksPath and existing hooks before selecting Warden's directory (see docs/hook-ecosystem-bridge.md)", effective, expected)
}
