package domain

import "testing"

// credentials judges the commits of a push too, which no input file shows.
func TestCacheable_NeverCredentials(t *testing.T) {
	p := ResolvedPolicy{Hook: PrePush, Steps: []StepName{StepCredentials, StepLint}, Cache: map[StepName][]string{StepCredentials: {"**"}, StepLint: {"**"}}}
	if p.Cacheable(StepCredentials) || !p.Cacheable(StepLint) {
		t.Errorf("credentials %v, lint %v", p.Cacheable(StepCredentials), p.Cacheable(StepLint))
	}
}
