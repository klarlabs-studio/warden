package domain

import (
	"strings"
	"testing"
)

func TestLaneNotesRef(t *testing.T) {
	got, err := LaneNotesRef("linux/amd64")
	if err != nil || got != "refs/notes/warden-lane/linux-amd64" {
		t.Errorf("ref = %q, %v", got, err)
	}
	for _, bad := range []string{"", "linux", "linux/../x", "linux/amd64/v3", "Linux/AMD64"} {
		if ref, err := LaneNotesRef(bad); err == nil {
			t.Errorf("%q gave %q", bad, ref)
		}
	}
}

// A lane record is never a push's note, and what it is about is signed.
func TestLaneRecord_IsNotAPushNote(t *testing.T) {
	rec := RunRecord{Lane: LaneRelease, LaneCommit: "abc", EvidenceChainRoot: "h",
		Evidence: []EvidenceEntry{{Kind: "unit.pass", Hash: "h"}}}
	if rec.Attests("abc") {
		t.Error("a lane record attests a commit")
	}
	rec.CommitSHA = "abc" // moved by hand into the push's field
	if rec.Attests("abc") {
		t.Error("a record that names a lane attests a commit")
	}
	payload, err := rec.SigningPayload()
	if err != nil || !strings.Contains(string(payload), `"lane":"release"`) || !strings.Contains(string(payload), `"lane_commit_sha":"abc"`) {
		t.Errorf("payload %s, %v", payload, err)
	}
}
