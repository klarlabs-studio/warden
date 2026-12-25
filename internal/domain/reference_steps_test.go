package domain

import (
	"reflect"
	"testing"
)

// ADR 0020: a note's steps against the reference policy's. Missing keeps the
// reference's order; extra keeps the note's. Neither is a verdict.
func TestCompareToReference(t *testing.T) {
	for name, tc := range map[string]struct {
		reference, ran []StepName
		missing, extra []StepName
	}{
		"all run":         {[]StepName{"lint", "unit"}, []StepName{"lint", "unit"}, nil, nil},
		"one dropped":     {[]StepName{"lint", "unit", "e2e"}, []StepName{"lint", "e2e"}, []StepName{"unit"}, nil},
		"renamed":         {[]StepName{"lint", "unit"}, []StepName{"lint", "unit-tests"}, []StepName{"unit"}, []StepName{"unit-tests"}},
		"more than asked": {[]StepName{"lint"}, []StepName{"lint", "unit"}, nil, []StepName{"unit"}},
		"empty reference": {nil, []StepName{"lint"}, nil, []StepName{"lint"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := CompareToReference(tc.reference, tc.ran)
			if !reflect.DeepEqual(got.Missing, tc.missing) || !reflect.DeepEqual(got.Extra, tc.extra) {
				t.Errorf("CompareToReference = %+v, want missing %v extra %v", got, tc.missing, tc.extra)
			}
		})
	}
}
