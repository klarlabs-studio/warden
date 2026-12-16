package service

import (
	"fmt"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// trustedBase is the commit whose configuration decides which reuse
// declarations count for commit (#440): the base branch as it stood before
// commit's change, the same side TrustedKeysAt and ForgeConfigAt read a
// range gate's trust from.
//
// The base branch is the remote's default branch (<remote>/HEAD, else
// <remote>/main, else <remote>/master); only when the remote has none of
// these is <remote>/<branch> used. The default branch comes first because it
// is the side that is reviewed: a feature branch's earlier pushes are the
// change itself.
//
// The first of those refs that exists is the one used. If commit shares no
// history with it, or it does not exist at all, there is no trusted side, and
// "" is returned: the caller then honors no declaration. Falling through to
// the next ref would let an orphan history name its own branch as the base.
//
// A commit already on the base branch (the merge-base is the commit itself)
// is judged by its first parent: the branch before the commit landed.
func (s *Service) trustedBase(commit, branch string) string {
	refs := []string{"HEAD", "main", "master"}
	if b := strings.TrimSpace(branch); b != "" && !strings.HasPrefix(b, "-") {
		refs = append(refs, b)
	}
	for _, name := range refs {
		ref := "refs/remotes/" + s.remote + "/" + name
		if _, err := s.repo.ResolveSHA(ref + "^{commit}"); err != nil {
			continue
		}
		mb, err := s.repo.MergeBaseOf(commit, ref)
		if err != nil || mb == "" {
			return ""
		}
		if mb != commit {
			return mb
		}
		parent, err := s.repo.ResolveSHA(commit + "^1")
		if err != nil {
			return "" // a root commit: nothing came before it
		}
		return parent
	}
	return ""
}

// trustedDeclarations is the configuration whose reuse declarations count
// for commit gated for branch (see trustedBase and
// policy.WithTrustedDeclarations). With no trusted base it is the empty
// configuration, so no `tree_safe:` is honored. A base whose configuration
// cannot be read is an error, and the caller must then allow no reuse at all:
// a broken base config must never widen what passes.
func (s *Service) trustedDeclarations(commit, branch string) (domain.Config, error) {
	base := s.trustedBase(commit, branch)
	if base == "" {
		return domain.Config{}, nil
	}
	cfg, _, err := s.configurationAt(base)
	if err != nil {
		return domain.Config{}, fmt.Errorf("the trusted base %s's configuration cannot be read: %w", shortSHA(base), err)
	}
	return cfg, nil
}
