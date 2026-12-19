package service

import (
	"fmt"
	"slices"

	"go.klarlabs.de/warden/internal/infrastructure/git"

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
	// source is where sha came from, for a verify's answer (#460): "caller"
	// for a pinned anchor, "ref <name>" for one read from a ref that nothing
	// here verifies.
	source string
}

// anchorFor is the trusted anchor of a reuse verify: the caller's pin when
// there is one (#460), otherwise the remote's default branch ref. A pin must
// be a full object id naming a commit, read hash-verified; anything else
// leaves no anchor, and why says so.
func (s *Service) anchorFor(pin string) (declAnchor, error) {
	if pin == "" {
		return s.defaultAnchor()
	}
	if !git.IsObjectID(pin) {
		return declAnchor{why: fmt.Sprintf("the trusted anchor %q is not a full object id", pin)}, nil
	}
	sha, found, err := s.repo.CommitAt(pin)
	switch {
	case err != nil:
		return declAnchor{why: "the trusted anchor " + shortSHA(pin) + " cannot be read as a commit: " + err.Error()}, nil
	case !found || sha != pin:
		return declAnchor{why: "the trusted anchor " + shortSHA(pin) + " names no commit in this repository"}, nil
	}
	return declAnchor{sha: sha, name: "the trusted anchor " + shortSHA(sha), source: "caller"}, nil
}

// rangeAnchor is the anchor of a range gate: its own trusted BASE.
func rangeAnchor(baseSHA string) declAnchor {
	return declAnchor{sha: baseSHA, name: "the gate's base " + shortSHA(baseSHA)}
}

// defaultAnchor is the remote's default branch: <remote>/HEAD, else
// <remote>/main, else <remote>/master. It is the side that is reviewed, and
// it is never the branch under test: a feature branch's earlier pushes are
// the change itself, so a repository whose default branch has another name
// must say so through <remote>/HEAD. With none of the three, there is no
// trusted base and no declaration is honored.
//
// Only a ref that does not exist falls through to the next. Git failing in
// any other way is an error, and the caller allows no reuse: falling through
// on it could land on a ref a change controls.
func (s *Service) defaultAnchor() (declAnchor, error) {
	for _, name := range []string{"HEAD", "main", "master"} {
		sha, found, err := s.repo.CommitAt("refs/remotes/" + s.remote + "/" + name)
		if err != nil {
			return declAnchor{}, fmt.Errorf("cannot read %s/%s: %w", s.remote, name, err)
		}
		if found {
			return declAnchor{sha: sha, name: s.remote + "/" + name, source: "ref refs/remotes/" + s.remote + "/" + name}, nil
		}
	}
	return declAnchor{why: fmt.Sprintf("%[1]s has no default branch ref (%[1]s/HEAD, /main, /master) here, and the branch under test never stands in for one: "+
		"fetch the default branch, and if it is not main or master, name it with `git remote set-head %[1]s <branch>` (a clone without the remote's branches, or a repository with no remote, has none)",
		s.remote)}, nil
}

// declBase is the trusted base of one commit: the newest commit of the
// anchor's first-parent line that the commit contains (where its history
// meets the reviewed line), or, for a commit on that line, its first parent
// (the line before the commit landed). A commit the anchor reached only
// through a merge's second parent is not on the line: its own parents are the
// merged branch, so its base is where that branch forked. base is empty when
// there is none, and why then says so.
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
	fork, found, err := s.repo.MainlineFork(commit, a.sha)
	if err != nil {
		return b, fmt.Errorf("where %s meets %s: %w", shortSHA(commit), a.name, err)
	}
	if !found {
		b.why = shortSHA(commit) + " shares no history with " + a.name + "'s first-parent line"
		return b, nil
	}
	if fork != commit {
		b.base = fork
		return b, nil
	}
	// The parent from the commit's own verified bytes (warden#456).
	parents, err := s.repo.ParentsOf(commit)
	if err != nil {
		return b, fmt.Errorf("parent of %s: %w", shortSHA(commit), err)
	}
	if len(parents) == 0 {
		b.why = shortSHA(commit) + " is a root commit: nothing came before it"
		return b, nil
	}
	b.base = parents[0]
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

func (j reuseJudge) ReuseObstacles(resolved domain.ResolvedPolicy, sha, _ string) []string {
	a, err := j.s.defaultAnchor()
	if err != nil {
		return []string{"cannot find the trusted base: " + err.Error()}
	}
	return j.s.reuseObstacles(resolved, a, sha)
}
