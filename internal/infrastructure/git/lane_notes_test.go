package git

import (
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

const amd = "linux/amd64"

func laneRec(lane, run string) domain.RunRecord {
	return domain.RunRecord{Lane: lane, RunID: run}
}

func lanesOf(t *testing.T, r *Repo, sha, platform string) map[string]string {
	t.Helper()
	runs, err := r.ReadLaneResults(sha, platform)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for lane, rec := range runs {
		out[lane] = rec.RunID
	}
	return out
}

func mustWriteLane(t *testing.T, r *Repo, sha, platform string, rec domain.RunRecord) {
	t.Helper()
	if err := r.WriteLaneResult(sha, platform, rec); err != nil {
		t.Fatal(err)
	}
}

// A platform's ref holds the newest run of each lane and touches neither
// another platform's nor the push's note.
func TestLaneResults_AreKeptPerPlatformAndLane(t *testing.T) {
	dir := newTestRepo(t)
	r := &Repo{Dir: dir}
	sha, err := r.HeadSHA()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WriteNote(sha, domain.RunRecord{RunID: "push", CommitSHA: sha}); err != nil {
		t.Fatal(err)
	}
	mustWriteLane(t, r, sha, amd, laneRec("schedule", "s1"))
	mustWriteLane(t, r, sha, amd, laneRec("release", "r1"))
	mustWriteLane(t, r, sha, amd, laneRec("schedule", "s2"))
	mustWriteLane(t, r, sha, "linux/arm64", laneRec("release", "arm"))

	if got := lanesOf(t, r, sha, amd); len(got) != 2 || got["schedule"] != "s2" || got["release"] != "r1" {
		t.Errorf("amd64 = %v", got)
	}
	if got := lanesOf(t, r, sha, "linux/arm64"); len(got) != 1 || got["release"] != "arm" {
		t.Errorf("arm64 = %v", got)
	}
	if note, err := r.ReadNote(sha); err != nil || note == nil || note.RunID != "push" {
		t.Errorf("the push's note: %+v %v", note, err)
	}
}

// Of two machines' runs of one lane the later stays, and on a tie the one
// that did not pass.
func TestLaneResults_TheLaterRunOfALaneStays(t *testing.T) {
	for name, tc := range map[string]struct{ at, want string }{
		"the failure is later": {"2027-01-01T10:00:02Z", "red"},
		"the same second":      {"2027-01-01T10:00:01Z", "red"},
		"the failure is older": {"2027-01-01T10:00:00Z", "green"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newTestRepo(t)
			first := &Repo{Dir: dir}
			bare := setupBareRemote(t, dir)
			other := t.TempDir()
			gitRun(t, other, "clone", "-q", bare, ".")
			gitRun(t, other, "config", "user.email", "warden-test")
			gitRun(t, other, "config", "user.name", "t")
			second := &Repo{Dir: other}
			sha, err := first.HeadSHA()
			if err != nil {
				t.Fatal(err)
			}
			red := domain.RunRecord{Lane: "release", RunID: "red", LaneVerdict: domain.LaneFailed, Timestamp: tc.at}
			green := domain.RunRecord{Lane: "release", RunID: "green", LaneVerdict: domain.LanePassed, Timestamp: "2027-01-01T10:00:01Z"}
			mustWriteLane(t, first, sha, amd, red)
			if err := first.PushLaneResults("origin", amd); err != nil {
				t.Fatal(err)
			}
			mustWriteLane(t, second, sha, amd, green)
			if err := second.PushLaneResults("origin", amd); err != nil {
				t.Fatal(err)
			}
			if got := lanesOf(t, &Repo{Dir: bare}, sha, amd)["release"]; got != tc.want {
				t.Errorf("remote keeps %s, want %s", got, tc.want)
			}
		})
	}
}

// Two machines that ran different lanes of one commit both keep their result.
func TestLaneResults_TwoClonesPublishIntoOneNote(t *testing.T) {
	dir := newTestRepo(t)
	first := &Repo{Dir: dir}
	bare := setupBareRemote(t, dir)
	other := t.TempDir()
	gitRun(t, other, "clone", "-q", bare, ".")
	gitRun(t, other, "config", "user.email", "warden-test")
	gitRun(t, other, "config", "user.name", "t")
	second := &Repo{Dir: other}
	sha, err := first.HeadSHA()
	if err != nil {
		t.Fatal(err)
	}
	mustWriteLane(t, first, sha, amd, laneRec("release", "r1"))
	if err := first.PushLaneResults("origin", amd); err != nil {
		t.Fatal(err)
	}
	mustWriteLane(t, second, sha, amd, laneRec("schedule", "s1"))
	if err := second.PushLaneResults("origin", amd); err != nil {
		t.Fatal(err)
	}
	at := &Repo{Dir: bare}
	if got := lanesOf(t, at, sha, amd); len(got) != 2 || got["release"] != "r1" || got["schedule"] != "s1" {
		t.Errorf("remote = %v", got)
	}
}
