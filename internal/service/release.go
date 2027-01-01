package service

import (
	"fmt"
	"slices"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// ReleaseResult is the release condition of one commit (ADR 0025).
type ReleaseResult struct {
	Commit string               `json:"commit"`
	Met    bool                 `json:"met"`
	Steps  []domain.ReleaseStep `json:"steps"`
	// Reference is the target the caller named, ReferenceSHA what it resolved
	// to, and ReferenceError why it could not be read; that is not met.
	Reference      string `json:"reference,omitempty"`
	ReferenceSHA   string `json:"reference_sha,omitempty"`
	ReferenceError string `json:"reference_error,omitempty"`
}

// VerifyRelease reports whether every step of steps.release, as committed at
// commitish, passed on exactly that commit in a run signed by one of
// trustedKeys, and no older than maxAge (zero: any age). The keys are the
// caller's: the commit under test does not choose who may vouch for it. With
// against, every step of that target's steps.release must have passed too, on
// the platform the target counts it on.
func (s *Service) VerifyRelease(commitish, against string, trustedKeys []string, maxAge time.Duration) (ReleaseResult, error) {
	sha, err := s.resolveCommit(commitish)
	if err != nil {
		return ReleaseResult{}, err
	}
	cfg, _, err := s.configurationAt(sha)
	if err != nil {
		return ReleaseResult{}, fmt.Errorf("the configuration of %s cannot be read: %w", shortSHA(sha), err)
	}
	res := ReleaseResult{Commit: sha, Reference: against}
	var ref domain.Config
	if against != "" {
		if res.ReferenceSHA, err = s.resolveCommit(against); err == nil {
			ref, _, err = s.configurationAt(res.ReferenceSHA)
		}
		if err != nil {
			res.ReferenceError = fmt.Sprintf("the reference %s cannot be read: %v", against, err)
		}
	}
	steps, refSteps := cfg.Steps[domain.LaneRelease], ref.Steps[domain.LaneRelease]
	if len(steps) == 0 && len(refSteps) == 0 && res.ReferenceError == "" {
		return ReleaseResult{}, fmt.Errorf("no step is listed under steps.release in %s", shortSHA(sha))
	}
	runs, err := s.repo.LaneResultsEverywhere(s.remote, sha, domain.LaneRelease)
	if err != nil {
		return ReleaseResult{}, err
	}
	question := domain.ReleaseQuestion{
		Commit: sha, Steps: steps, Platforms: cfg.Platforms,
		Trusted: func(rec *domain.RunRecord) bool { return rec.SignedByAny(trustedKeys) },
		MaxAge:  maxAge, Now: time.Now(),
	}
	res.Steps = domain.JudgeRelease(question, runs)
	question.Steps, question.Platforms = refSteps, ref.Platforms
	for _, step := range domain.JudgeRelease(question, runs) {
		if !slices.Contains(res.Steps, step) {
			res.Steps = append(res.Steps, step)
		}
	}
	res.Met = res.ReferenceError == ""
	for _, step := range res.Steps {
		res.Met = res.Met && step.Met
	}
	return res, nil
}
