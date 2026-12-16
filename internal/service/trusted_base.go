package service

import (
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/policy"
)

// declAnchor is the trusted commit that reuse declarations are judged
// against (#440): the reviewed side, the way a range gate's BASE is for
// TrustedKeysAt and ForgeConfigAt. sha is empty when there is none, and why
// then says so in words a reader can act on.
type declAnchor struct {
	sha  string
	name string // how the anchor is named in a refusal: "origin/main", "the gate's base 1a2b3c"
	why  string
}

// rangeAnchor is the anchor of a range gate: its own trusted BASE.
func rangeAnchor(baseSHA string) declAnchor {
	return declAnchor{sha: baseSHA, name: "the gate's base " + shortSHA(baseSHA)}
}

// defaultAnchor is the remote's default branch: <remote>/HEAD, else
// <remote>/main, else <remote>/master; only when the remote has none of
// these, <remote>/<branch>. The default branch comes first because it is the
// side that is reviewed: a feature branch's earlier pushes are the change
// itself.
//
// Only a ref that does not exist falls through to the next. Git failing in
// any other way is an error, and the caller allows no reuse: falling through
// on it could land on a ref a change controls.
func (s *Service) defaultAnchor(branch string) (declAnchor, error) {
	names := []string{"HEAD", "main", "master"}
	if b := strings.TrimSpace(branch); b != "" && !strings.HasPrefix(b, "-") && !slices.Contains(names, b) {
		names = append(names, b)
	}
	for _, name := range names {
		sha, found, err := s.repo.CommitAt("refs/remotes/" + s.remote + "/" + name)
		if err != nil {
			return declAnchor{}, fmt.Errorf("cannot read %s/%s: %w", s.remote, name, err)
		}
		if found {
			return declAnchor{sha: sha, name: s.remote + "/" + name}, nil
		}
	}
	return declAnchor{why: fmt.Sprintf("%s has no default branch ref (%s/HEAD, /main, /master) here: a clone without the remote's branches, or a repository with no remote",
		s.remote, s.remote)}, nil
}

// declBase is the trusted base of one commit: where the commit's history
// meets the anchor, or, for a commit the anchor already contains, its first
// parent (the branch before the commit landed). base is empty when there is
// none, and why then says so.
type declBase struct {
	commit string
	base   string
	cfg    domain.Config
	why    string
}

func (s *Service) baseAgainst(commit string, a declAnchor) (declBase, error) {
	b := declBase{commit: commit}
	if a.sha == "" {
		b.why = a.why
		return b, nil
	}
	mb, found, err := s.repo.MergeBaseFound(commit, a.sha)
	if err != nil {
		return b, fmt.Errorf("merge-base of %s and %s: %w", shortSHA(commit), a.name, err)
	}
	if !found {
		b.why = shortSHA(commit) + " shares no history with " + a.name
		return b, nil
	}
	if mb != commit {
		b.base = mb
		return b, nil
	}
	parent, found, err := s.repo.CommitAt(commit + "^1")
	if err != nil {
		return b, fmt.Errorf("parent of %s: %w", shortSHA(commit), err)
	}
	if !found {
		b.why = shortSHA(commit) + " is a root commit: nothing came before it"
		return b, nil
	}
	b.base = parent
	return b, nil
}

// trustedBases are the trusted bases of commits against a: every commit whose
// reuse is at stake, the one under test and the one whose proof or verdict it
// would use. Each one's base must vouch for a declaration, so a series that
// introduces a declaration cannot vouch for itself through a later commit of
// its own: after a rebase-merge, C2's parent C1 carries the PR's declaration,
// and P2's fork point does not.
//
// A base whose configuration cannot be read is an error, and the caller must
// then allow no reuse at all: a broken base config must never widen what
// passes.
func (s *Service) trustedBases(a declAnchor, commits ...string) ([]declBase, error) {
	var out []declBase
	for _, c := range commits {
		if c == "" || slices.ContainsFunc(out, func(b declBase) bool { return b.commit == c }) {
			continue
		}
		b, err := s.baseAgainst(c, a)
		if err != nil {
			return nil, err
		}
		if b.base != "" {
			if b.cfg, _, err = s.configurationAt(b.base); err != nil {
				return nil, fmt.Errorf("the trusted base %s's configuration cannot be read: %w", shortSHA(b.base), err)
			}
		}
		out = append(out, b)
	}
	return out, nil
}

// withBases is resolved with its reuse declarations limited by bases. A
// commit with no trusted base contributes an empty configuration, which
// honors no tree_safe.
func withBases(resolved domain.ResolvedPolicy, bases []declBase) domain.ResolvedPolicy {
	cfgs := make([]domain.Config, len(bases))
	for i := range bases {
		cfgs[i] = bases[i].cfg
	}
	return policy.WithTrustedDeclarations(resolved, cfgs...)
}

// unhonored names, for each tree_safe declaration of resolved that the bases
// did not vouch for and whose step is commit-scoped as a result, the first
// base that refused it and why. A refusal that only said "commit-scoped
// steps: check" would leave a reader with a tree_safe: [check] in front of
// them guessing.
func unhonored(resolved domain.ResolvedPolicy, bases []declBase) []string {
	trusted := withBases(resolved, bases)
	var out []string
	for _, st := range resolved.Steps {
		if !resolved.TreeSafeSteps[st] || trusted.TreeSafeSteps[st] || !trusted.CommitScoped(st) {
			continue
		}
		for i := range bases {
			b := &bases[i]
			switch {
			case b.base == "":
				out = append(out, fmt.Sprintf("tree_safe %s not honored: no trusted base for %s: %s", st, shortSHA(b.commit), b.why))
			case !policy.DeclaresTreeSafe(&b.cfg, st, resolved.Commands[string(st)]):
				out = append(out, fmt.Sprintf("tree_safe %s not honored: the trusted base %s of %s does not declare it for this command; a declaration counts once it is on the base branch",
					st, shortSHA(b.base), shortSHA(b.commit)))
			default:
				continue
			}
			break
		}
	}
	return out
}

// reuseObstacles is what keeps a proof of resolved, judged for commits against
// a, from being reused: the commit-scoped steps under the trusted bases'
// declarations, why a declaration was not honored, and any other obstacle.
// An unreadable base is itself the obstacle.
func (s *Service) reuseObstacles(resolved domain.ResolvedPolicy, a declAnchor, commits ...string) []string {
	bases, err := s.trustedBases(a, commits...)
	if err != nil {
		return []string{err.Error()}
	}
	return append(domain.TreeReuseObstacles(withBases(resolved, bases)), unhonored(resolved, bases)...)
}

// reuseJudge lets the runner ask the question verify asks, with the same code,
// so a run never calls a proof reusable that verify will refuse.
type reuseJudge struct{ s *Service }

func (j reuseJudge) ReuseObstacles(resolved domain.ResolvedPolicy, sha, branch string) []string {
	a, err := j.s.defaultAnchor(branch)
	if err != nil {
		return []string{"cannot find the trusted base: " + err.Error()}
	}
	return j.s.reuseObstacles(resolved, a, sha)
}
