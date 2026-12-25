package service

import (
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

const refTestConfig = "steps: { pre_push: [lint, unit] }\ncommands: { lint: \"true\", unit: \"true\" }\nrules: []\n"

// Review of a6a58e8c, (1): the commit is resolved once, by the verification,
// and ReferenceSteps compares exactly that commit. A name such as HEAD is
// refused, so nothing can resolve it a second time to another commit.
func TestReferenceSteps_TakesTheResolvedCommitOnly(t *testing.T) {
	dir, svc := newRepoSvc(t)
	gitIn(t, dir, "branch", "-M", "main")
	commitConfig(t, dir, refTestConfig, "adopt")
	sha := writeCommit(t, dir, "a.txt", "a", "change")
	if _, err := svc.ReferenceSteps("main", "HEAD", &domain.RunRecord{}); err == nil {
		t.Error("a name for the commit was accepted; it must be the resolved SHA")
	}
	cmp, err := svc.ReferenceSteps("main", sha, &domain.RunRecord{StepsRun: []domain.StepName{"lint"}})
	if err != nil {
		t.Fatal(err)
	}
	if cmp.SHA != sha || !cmp.Own {
		t.Errorf("the reference is resolved once and printed as used: %+v", cmp)
	}
}

// Review of a6a58e8c, (4): a comparison that cannot be made is reported on
// the comparison, not returned as an error that fails verify: a reference
// that does not resolve, a config at the reference that does not load, and a
// commit with no merge base with the reference.
func TestReferenceSteps_AComparisonThatCannotBeMadeIsReported(t *testing.T) {
	dir, svc := newRepoSvc(t)
	gitIn(t, dir, "branch", "-M", "main")
	commitConfig(t, dir, refTestConfig, "adopt")
	sha := writeCommit(t, dir, "a.txt", "a", "change")

	gitIn(t, dir, "checkout", "-q", "-b", "broken")
	commitConfig(t, dir, "steps: [", "a config that does not load")
	gitIn(t, dir, "checkout", "-q", "--orphan", "unrelated")
	gitIn(t, dir, "rm", "-rq", "--cached", ".")
	commitConfig(t, dir, refTestConfig, "no shared history")
	gitIn(t, dir, "checkout", "-q", "-f", "main")

	for ref, why := range map[string]string{
		"nosuchbranch": "resolve the reference",
		"broken":       "read the reference policy",
		"unrelated":    "merge base",
	} {
		cmp, err := svc.ReferenceSteps(ref, sha, &domain.RunRecord{StepsRun: []domain.StepName{"lint", "unit"}})
		if err != nil {
			t.Errorf("%s: returned as an error, which fails verify: %v", ref, err)
			continue
		}
		if !strings.Contains(cmp.Error, why) || cmp.Missing != nil {
			t.Errorf("%s: comparison = %+v, want an error naming %q", ref, cmp, why)
		}
	}
}
