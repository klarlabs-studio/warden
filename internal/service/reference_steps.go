package service

import (
	"fmt"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/config"
)

// ReferenceSteps compares what rec's gate ran for commitSHA with what the
// policy at the tip of ref runs for the same change (ADR 0020).
//
// commitSHA must be the full object name the verification already resolved:
// a name such as HEAD is refused, so the comparison is always about the commit
// that was verified. ref is resolved here, once, and the comparison carries
// the commit it resolved to; that is the commit printed and used.
//
// The reference is read at ref, the target branch the caller names: the
// commit under verification cannot change it, and choosing a fork point does
// not move it. Its rules are matched against the change from the merge base
// of commitSHA and ref. A comparison that cannot be made (ref does not
// resolve, its config does not load, no merge base) is reported in the
// comparison's Error, not returned: it decides nothing unless the caller
// requires reference steps. rec and carried are the Record and the Carried of
// one validated VerifyResult.
func (s *Service) ReferenceSteps(ref, commitSHA string, rec *domain.RunRecord, carried ...domain.StepName) (domain.ReferenceComparison, error) {
	if !domain.IsFullObjectName(commitSHA) {
		return domain.ReferenceComparison{}, fmt.Errorf("compare with the reference: %q is not a resolved commit", commitSHA)
	}
	refSHA, err := s.repo.ResolveSHA(ref)
	if err != nil {
		return domain.ReferenceComparison{Ref: ref, Error: fmt.Sprintf("resolve the reference %q: %v", ref, err)}, nil
	}
	if refSHA == commitSHA {
		return domain.ReferenceComparison{Ref: ref, SHA: refSHA, Own: true}, nil
	}
	policy, lanes, err := s.referencePolicy(refSHA, commitSHA)
	if err != nil {
		return domain.ReferenceComparison{Ref: ref, SHA: refSHA, Error: err.Error()}, nil
	}
	var note domain.RunRecord
	if rec != nil {
		note = *rec
	}
	cmp := domain.CompareToReference(policy, note, carried...)
	cmp.Ref, cmp.SHA = ref, refSHA
	cmp.Unlisted, cmp.Replatformed = lanes.Unlisted, lanes.Replatformed
	return cmp, nil
}

// referencePolicy is the pre-push policy the config at refSHA resolves to for
// the change from merge-base(commit, ref) to commit. A reference config that
// will not load is an error, never "no steps": a broken file must not make
// every note look complete. lanes is how the commit's own release and schedule
// lists differ from the reference's.
func (s *Service) referencePolicy(refSHA, commitSHA string) (policy domain.ResolvedPolicy, lanes domain.LaneChanges, err error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(refSHA, rel)
	})
	if err != nil {
		return policy, lanes, fmt.Errorf("read the reference policy at %s: %w", short12(refSHA), err)
	}
	base, err := s.repo.MergeBaseOf(commitSHA, refSHA)
	if err != nil {
		return policy, lanes, fmt.Errorf("no merge base of %s and the reference: %w", short12(commitSHA), err)
	}
	diff, err := s.repo.DiffStatsBetween(base, commitSHA)
	if err != nil {
		return policy, lanes, fmt.Errorf("diff of %s against the merge base: %w", short12(commitSHA), err)
	}
	own, _, err := s.configurationAt(commitSHA)
	if err != nil {
		return policy, lanes, fmt.Errorf("read the configuration of %s: %w", short12(commitSHA), err)
	}
	return application.EffectivePolicy(cfg, domain.PrePush, "", diff), domain.CompareLanes(cfg, own), nil
}

func short12(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
