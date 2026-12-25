package service

import (
	"fmt"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/config"
)

// ReferenceSteps compares the steps rec's gate ran for sha with the steps the
// policy at the tip of ref runs for the same change (ADR 0020).
//
// The reference is read at ref, the target branch the caller names: the
// commit under verification cannot change it, and choosing a fork point does
// not move it. Its rules are matched against the change from the merge base
// of sha and ref, so a step the target's own rules let this change skip is
// not named. Nothing in the note chooses the reference.
func (s *Service) ReferenceSteps(ref, sha string, rec *domain.RunRecord) (domain.ReferenceComparison, error) {
	refSHA, err := s.repo.ResolveSHA(ref)
	if err != nil {
		return domain.ReferenceComparison{}, fmt.Errorf("resolve reference %q: %w", ref, err)
	}
	commitSHA, err := s.repo.ResolveSHA(sha)
	if err != nil {
		return domain.ReferenceComparison{}, fmt.Errorf("resolve commit %q: %w", sha, err)
	}
	if refSHA == commitSHA {
		return domain.ReferenceComparison{Ref: ref, SHA: refSHA, Own: true}, nil
	}
	steps, err := s.referencePolicySteps(refSHA, commitSHA)
	if err != nil {
		return domain.ReferenceComparison{}, err
	}
	var ran []domain.StepName
	if rec != nil {
		ran = rec.StepsRun
	}
	cmp := domain.CompareToReference(steps, ran)
	cmp.Ref, cmp.SHA = ref, refSHA
	return cmp, nil
}

// referencePolicySteps is the pre-push step list the config at refSHA
// resolves to for the change from merge-base(commit, ref) to commit. A
// reference config that will not load is an error, never "no steps": a broken
// file must not make every note look complete.
func (s *Service) referencePolicySteps(refSHA, commitSHA string) ([]domain.StepName, error) {
	cfg, err := config.ResolveAtRef(func(rel string) ([]byte, bool, error) {
		return s.repo.FileAtRef(refSHA, rel)
	})
	if err != nil {
		return nil, fmt.Errorf("read the reference policy at %s: %w", short12(refSHA), err)
	}
	base, err := s.repo.MergeBaseOf(commitSHA, refSHA)
	if err != nil {
		return nil, fmt.Errorf("merge base of %s and the reference: %w", short12(commitSHA), err)
	}
	diff, err := s.repo.DiffStatsBetween(base, commitSHA)
	if err != nil {
		return nil, fmt.Errorf("diff of %s against the merge base: %w", short12(commitSHA), err)
	}
	return application.EffectivePolicy(cfg, domain.PrePush, "", diff).Steps, nil
}

func short12(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
