package domain

import "slices"

// ReferenceComparison is a note's steps against the steps the target branch's
// policy runs for the same change (ADR 0020). It is a report, never a
// verdict: only --require-reference-steps turns Missing into a failure.
type ReferenceComparison struct {
	// Ref is the reference as the caller named it, SHA the commit it resolved
	// to. verify prints both, so a stale ref is visible.
	Ref string `json:"ref"`
	SHA string `json:"sha"`
	// Own is set when the reference is the verified commit itself: the
	// target's own policy, compared with nothing.
	Own bool `json:"own,omitempty"`
	// Missing are the reference's steps the note did not run, in the
	// reference's order; Extra the note's steps the reference does not have,
	// in the note's order.
	Missing []StepName `json:"-"`
	Extra   []StepName `json:"-"`
}

// CompareToReference names the steps reference runs that ran does not, and
// the reverse.
func CompareToReference(reference, ran []StepName) ReferenceComparison {
	var out ReferenceComparison
	for _, s := range reference {
		if !slices.Contains(ran, s) {
			out.Missing = append(out.Missing, s)
		}
	}
	for _, s := range ran {
		if !slices.Contains(reference, s) {
			out.Extra = append(out.Extra, s)
		}
	}
	return out
}
