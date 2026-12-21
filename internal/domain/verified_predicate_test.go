package domain

import "testing"

// Verified is exactly the Verified bucket of Counts: every surface that says
// "verified" reads it, so none can call a commit verified that the tally
// calls something else (#493).
func TestCommitStatus_VerifiedIsTheVerifiedBucket(t *testing.T) {
	cases := []CommitStatus{
		{SHA: "v", HasNote: true, ChainIntact: true},
		{SHA: "rr", HasNote: true, ChainIntact: true, RecheckRefused: []string{"x"}},
		{SHA: "nr", HasNote: true, ChainIntact: true, NotRechecked: []StepName{"lint"}},
		{SHA: "af", HasNote: true, ChainIntact: true, Affected: true},
		{SHA: "sr", HasNote: true, ChainIntact: true, SignerRefused: "unsigned"},
		{SHA: "df", HasNote: true, NoteDefect: DefectChainBroken},
		{SHA: "cv", CoveredBy: "tip"},
		{SHA: "gap"},
	}
	for _, c := range cases {
		inBucket := AuditReport{Commits: []CommitStatus{c}}.Counts().Verified == 1
		if c.Verified() != inBucket {
			t.Errorf("%s: Verified() = %v, but Counts puts it in Verified = %v", c.SHA, c.Verified(), inBucket)
		}
	}
}
