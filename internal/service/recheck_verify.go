package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// recheckObstacles judges a rechecked note (ADR 0013 §5): a re-attestation
// of target that re-ran the commit-scoped steps against target and carries
// the tree-scoped verdicts of the run it relocated. It names every reason
// rec is not a proof of target; empty means it is one.
//
// Nothing the note says about what it re-ran is taken on trust beyond its
// signature: what target requires (R), which of that is commit-scoped (S*)
// and the base the change is measured from are all recomputed here, from
// the configuration committed at target and the trusted anchor.
//
// trustedKeys are the caller's pins. Without any, both signers must be on
// the roster committed at the trusted anchor: a rechecked note vouches for a
// run of repository code, so who ran it matters, and carried trust never
// applies. anchor is the range gate's base, or nil for the remote's default
// branch.
func (s *Service) recheckObstacles(target string, rec *domain.RunRecord, trustedKeys []string, anchor *declAnchor) []string {
	return s.recheckObstaclesBy(target, rec, anchor, func(a declAnchor) (signerJudge, error) {
		return s.recheckTrust(trustedKeys, a)
	})
}

// signerJudge reports whether r's signer may vouch for commit at. A judge
// that ignores at is one key set for every signer; doctor's, under an anchor
// with retired keys (ADR 0014 §3), judges each signer at its own commit: the
// outer note at the target, a carried original at the commit it attests.
type signerJudge func(r *domain.RunRecord, at string) bool

// recheckObstaclesBy is recheckObstacles with the signer judge built by
// judgeFor from the trusted anchor.
func (s *Service) recheckObstaclesBy(target string, rec *domain.RunRecord, anchor *declAnchor, judgeFor func(declAnchor) (signerJudge, error)) []string {
	var why []string
	add := func(format string, args ...any) { why = append(why, fmt.Sprintf(format, args...)) }

	a, err := s.anchorOrDefault(anchor)
	if err != nil {
		return []string{"cannot find the trusted anchor: " + err.Error()}
	}
	if a.sha == "" {
		return []string{a.why}
	}
	trusted, err := judgeFor(a)
	if err != nil {
		return []string{err.Error()}
	}

	// The note itself: its own run, signed by a trusted key, bound to target.
	switch {
	case !rec.Signed() || !rec.VerifySignature():
		add("the note's own signature does not verify")
	case !trusted(rec, target):
		add("the note's signer %s is not trusted: a rechecked note vouches for its own run, so carried trust does not apply", rec.SignerFingerprint())
	}
	if d := rec.AttestDefect(target); d != "" {
		add("it does not attest %s: %s", shortSHA(target), d)
	}
	if len(rec.NotRechecked) > 0 {
		add("it names steps as not rechecked: %s", joinSteps(rec.NotRechecked))
	}
	if rec.CoversFrom != "" {
		add("it claims a push span, which a re-attestation never has")
	}

	orig := rec.CarriedOriginal
	if rec.ReattestedFrom == "" || orig == nil {
		add("it carries no original run")
		return why
	}
	why = append(why, s.sourceObstacles(target, rec, trusted)...)
	why = append(why, scopeObstacles(rec, orig, s.treeOf(target))...)

	base, err := s.baseAgainst(target, a)
	switch {
	case err != nil:
		add("cannot find %s's trusted base: %v", shortSHA(target), err)
		return why
	case base.base == "":
		add("%s has no trusted base: %s", shortSHA(target), base.why)
		return why
	case rec.RecheckBase != base.base:
		add("its recheck base %s is not %s's trusted base %s", shortSHA(rec.RecheckBase), shortSHA(target), shortSHA(base.base))
	}
	why = append(why, s.requiredObstacles(target, rec, base.base, a)...)

	for _, st := range rec.Rechecked {
		if !slices.Contains(rec.StepsRun, st) {
			add("%s is named rechecked but is not in the re-run", st)
		}
	}
	return why
}

// anchorOrDefault is anchor, or the remote's default branch when nil.
func (s *Service) anchorOrDefault(anchor *declAnchor) (declAnchor, error) {
	if anchor != nil {
		return *anchor, nil
	}
	return s.defaultAnchor()
}

// recheckTrust is who may sign a rechecked note and the original it
// carries: the caller's pins, or else the roster committed at the anchor,
// whose retired keys vouch within their bound (ADR 0014 §3, #500), each
// signer judged at its own commit.
func (s *Service) recheckTrust(trustedKeys []string, a declAnchor) (signerJudge, error) {
	if len(trustedKeys) > 0 {
		return judgeKeys(trustedKeys), nil
	}
	roster, retired, err := s.RosterAt(a.sha)
	if err != nil {
		return nil, fmt.Errorf("cannot read the roster at %s: %w", a.name, err)
	}
	if len(roster) == 0 && len(retired) == 0 {
		return func(*domain.RunRecord, string) bool { return false }, nil
	}
	return s.anchorJudge(domain.TrustAnchor{Keys: roster, Retired: retired}), nil
}

// sourceObstacles checks the carried original against the note object it
// was judged from (ADR 0013 §2): read once by its id, hash-verified, and
// holding exactly the carried record, which must attest its own commit under
// a trusted key, with that commit's tree equal to target's.
func (s *Service) sourceObstacles(target string, rec *domain.RunRecord, trusted signerJudge) []string {
	var why []string
	add := func(format string, args ...any) { why = append(why, fmt.Sprintf(format, args...)) }
	orig := rec.CarriedOriginal
	var obj *git.NoteObject
	var err error
	if rec.Statement == nil {
		obj, err = s.repo.ReadNoteObject(rec.SourceNote)
	}
	switch {
	case rec.Statement != nil:
		// Format 2 carries the original's signed bytes whole, so there is no
		// second copy that it could differ from.
	case err != nil:
		add("the source note %s cannot be read: %v", shortSHA(rec.SourceNote), err)
	case obj.HashedID != rec.SourceNote:
		add("the source note %s's bytes do not hash to its id", shortSHA(rec.SourceNote))
	case obj.Record == nil || !sameRecord(obj.Record, orig):
		add("the source note %s does not hold the carried original", shortSHA(rec.SourceNote))
	}
	if orig.IsExternal() || !orig.Attests(rec.ReattestedFrom) || !orig.VerifySignature() || !trusted(orig, rec.ReattestedFrom) {
		add("the carried original is not a trusted proof of %s", shortSHA(rec.ReattestedFrom))
	}
	if src, tgt := s.treeOf(rec.ReattestedFrom), s.treeOf(target); src == "" || src != tgt {
		add("%s and %s do not have the same tree", shortSHA(rec.ReattestedFrom), shortSHA(target))
	}
	return why
}

// scopeObstacles checks the carried original's tree scope (ADR 0013 §2): a
// version that binds the operator configuration, signed, for target's tree,
// with the fingerprint the note says the recheck matched.
func scopeObstacles(rec, orig *domain.RunRecord, tree string) []string {
	scope := orig.TreeScope
	switch {
	case scope == nil:
		return []string{"the carried original has no tree scope: its run was not proven with --proof-key tree, so nothing ties its verdicts to an environment"}
	case !scope.Readable():
		return []string{fmt.Sprintf("tree scope version %d is not one this warden reads", scope.Version)}
	case !scope.BindsOperatorConfig():
		return []string{fmt.Sprintf("tree scope version %d binds no operator configuration", scope.Version)}
	}
	var why []string
	if !orig.TreeScopeSigned() {
		why = append(why, "the carried original's tree scope signature does not verify")
	}
	if tree == "" || scope.Tree != tree {
		why = append(why, "the carried tree scope names tree "+shortSHA(scope.Tree)+", not the commit's")
	}
	if rec.RecheckScope == nil {
		why = append(why, "it names no recheck scope")
	} else if mm := scope.Fingerprint.Mismatches(*rec.RecheckScope); len(mm) > 0 {
		why = append(why, "the recheck scope differs from the carried tree scope: "+strings.Join(mm, ", "))
	}
	return why
}

// requiredObstacles recomputes what target's own change requires (ADR 0013
// §1): its policy at target with the rules re-matched against base..target,
// on the reviewed branch. Every required step must be a tree-scoped verdict
// of the carried run or rechecked; every commit-scoped one must be
// rechecked.
func (s *Service) requiredObstacles(target string, rec *domain.RunRecord, base string, a declAnchor) []string {
	cfg, _, err := s.configurationAt(target)
	if err != nil {
		return []string{"the configuration at " + shortSHA(target) + " cannot be read: " + err.Error()}
	}
	branch, err := s.reviewedBranch()
	if err != nil {
		return []string{err.Error()}
	}
	diff, err := s.repo.VerifiedDiffStatsBetween(base, target)
	if err != nil {
		return []string{"cannot read the change " + shortSHA(base) + ".." + shortSHA(target) + ": " + err.Error()}
	}
	required := application.EffectivePolicy(cfg, domain.PrePush, branch, diff)
	bases, err := s.trustedBases(a, target, rec.ReattestedFrom)
	if err != nil {
		return []string{err.Error()}
	}
	commitScoped := domain.CommitScopedSteps(withBases(required, bases))
	carried := s.carriedSteps(target, rec, &a)

	var why []string
	for _, st := range required.Steps {
		switch {
		case slices.Contains(commitScoped, st) && !slices.Contains(rec.Rechecked, st):
			why = append(why, fmt.Sprintf("%s is commit-scoped and was not rechecked on %s", st, shortSHA(target)))
		case !slices.Contains(carried, st) && !slices.Contains(rec.Rechecked, st):
			why = append(why, fmt.Sprintf("%s is required by %s's change (%s..%s) and was checked by neither the carried run nor the re-run",
				st, shortSHA(target), shortSHA(base), shortSHA(target)))
		}
	}
	return why
}

// carriedSteps are the steps of rec's original whose verdict depends on the
// tree alone, so that it stands for target too. It verifies nothing: rec must
// have passed recheckObstacles with the same anchor.
func (s *Service) carriedSteps(target string, rec *domain.RunRecord, anchor *declAnchor) []domain.StepName {
	commitScoped, _ := s.commitScopedOfRun(target, rec, anchor)
	return withoutSteps(rec.CarriedOriginal.StepsRun, commitScoped)
}

// reviewedBranch is the name of the remote's default branch, the line a
// rechecked commit has landed on: rules matching a branch are matched
// against it, never against a name the note supplies.
func (s *Service) reviewedBranch() (string, error) {
	if ref, err := s.repo.DefaultBranchRef(s.remote); err == nil {
		if name, ok := strings.CutPrefix(strings.TrimSpace(ref), s.remote+"/"); ok && name != "" && name != "HEAD" {
			return name, nil
		}
	}
	for _, name := range []string{"main", "master"} {
		if _, found, err := s.repo.CommitAt("refs/remotes/" + s.remote + "/" + name); err == nil && found {
			return name, nil
		}
	}
	return "", fmt.Errorf("%s has no default branch here, so the rules a rechecked commit must meet cannot be matched", s.remote)
}

// treeOf is commit's tree, or "" when it cannot be read.
func (s *Service) treeOf(commit string) string {
	tree, err := s.repo.TreeSHA(commit)
	if err != nil {
		return ""
	}
	return tree
}

// sameRecord reports whether a and b serialize identically.
func sameRecord(a, b *domain.RunRecord) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

func joinSteps(steps []domain.StepName) string {
	names := make([]string, len(steps))
	for i, st := range steps {
		names[i] = string(st)
	}
	return strings.Join(names, ", ")
}
