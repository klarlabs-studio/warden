package service

import (
	"fmt"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// ReleaseResult is the release condition of one commit (ADR 0025).
type ReleaseResult struct {
	Commit string               `json:"commit"`
	Met    bool                 `json:"met"`
	Steps  []domain.ReleaseStep `json:"steps"`
}

// VerifyRelease reports whether every step of steps.release, as committed at
// commitish, passed on exactly that commit in a run signed by one of
// trustedKeys, and no older than maxAge (zero: any age). The keys are the
// caller's: the commit under test does not choose who may vouch for it.
func (s *Service) VerifyRelease(commitish string, trustedKeys []string, maxAge time.Duration) (ReleaseResult, error) {
	sha, err := s.resolveCommit(commitish)
	if err != nil {
		return ReleaseResult{}, err
	}
	cfg, _, err := s.configurationAt(sha)
	if err != nil {
		return ReleaseResult{}, fmt.Errorf("the configuration of %s cannot be read: %w", shortSHA(sha), err)
	}
	steps := cfg.Steps[domain.LaneRelease]
	if len(steps) == 0 {
		return ReleaseResult{}, fmt.Errorf("no step is listed under steps.release in %s", shortSHA(sha))
	}
	runs, err := s.repo.LaneResultsEverywhere(s.remote, sha, domain.LaneRelease)
	if err != nil {
		return ReleaseResult{}, err
	}
	res := ReleaseResult{Commit: sha, Met: true, Steps: domain.JudgeRelease(domain.ReleaseQuestion{
		Commit: sha, Steps: steps, Platforms: cfg.Platforms,
		Trusted: func(rec *domain.RunRecord) bool { return rec.SignedByAny(trustedKeys) },
		MaxAge:  maxAge, Now: time.Now(),
	}, runs)}
	for _, step := range res.Steps {
		res.Met = res.Met && step.Met
	}
	return res, nil
}
