package git

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// A platform's notes ref holds, per commit, the newest run of each lane
// (ADR 0025). It is apart from NotesRef, so a scheduled or release run never
// replaces a push's note.

// WriteLaneResult keeps rec as its lane's run of sha on platform.
func (r *Repo) WriteLaneResult(sha, platform string, rec domain.RunRecord) error {
	ref, err := domain.LaneNotesRef(platform)
	if err != nil {
		return err
	}
	return r.updateNotes(ref, func(scratch string) error {
		runs, err := r.laneRuns(scratch, sha)
		if err != nil {
			return err
		}
		runs[rec.Lane] = rec
		return r.addLaneNote(scratch, sha, runs)
	})
}

// ReadLaneResults are the runs the platform's ref holds for sha, by lane.
func (r *Repo) ReadLaneResults(sha, platform string) (map[string]domain.RunRecord, error) {
	ref, err := domain.LaneNotesRef(platform)
	if err != nil {
		return nil, err
	}
	return r.laneRuns(ref, sha)
}

// laneRuns reads sha's note in notes. No note is no runs; one this warden
// does not know is kept: domain.ErrNewerNote.
func (r *Repo) laneRuns(notes, sha string) (map[string]domain.RunRecord, error) {
	content, _, _, found, err := r.noteContentIn(notes, sha)
	if err != nil || !found {
		return map[string]domain.RunRecord{}, err
	}
	var note domain.LaneResults
	if err := json.Unmarshal(content, &note); err != nil {
		return nil, fmt.Errorf("git: read the lane results of %s: %w", sha, err)
	}
	if note.Schema != domain.LaneSchema {
		return nil, domain.ErrNewerNote
	}
	if note.Runs == nil {
		note.Runs = map[string]domain.RunRecord{}
	}
	return note.Runs, nil
}

func (r *Repo) addLaneNote(notes, sha string, runs map[string]domain.RunRecord) error {
	payload, err := json.Marshal(domain.LaneResults{Schema: domain.LaneSchema, Runs: runs})
	if err != nil {
		return fmt.Errorf("git: marshal lane results: %w", err)
	}
	_, err = r.run("notes", "--ref="+notes, "add", "-f", "-m", string(payload), sha)
	return err
}

// LaneResultsEverywhere are sha's runs of lane by platform, from this clone
// and the remote together: of a platform both hold, the run that supersedes.
// A remote that cannot be asked is an error, for it may hold a later run that
// did not pass.
func (r *Repo) LaneResultsEverywhere(remote, sha, lane string) (map[string]domain.RunRecord, error) {
	const prefix = "refs/notes/warden-lane/"
	out := map[string]domain.RunRecord{}
	take := func(notes, ref string) error {
		platform := strings.Replace(strings.TrimPrefix(ref, prefix), "-", "/", 1)
		runs, err := r.laneRuns(notes, sha)
		if err != nil {
			return err
		}
		if rec, ok := runs[lane]; ok {
			if had, ok := out[platform]; !ok || supersedes(rec, had) {
				out[platform] = rec
			}
		}
		return nil
	}
	local, err := r.run("for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	for _, ref := range strings.Fields(local) {
		if err := take(ref, ref); err != nil {
			return nil, err
		}
	}
	listed, err := r.run("ls-remote", "--refs", remote, prefix+"*")
	if err != nil {
		return nil, fmt.Errorf("git: the lane results of the remote %s cannot be read: %w", remote, err)
	}
	for _, line := range strings.Split(listed, "\n") {
		_, ref, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		incoming, err := scratchNotesRef()
		if err != nil {
			return nil, err
		}
		if _, err := r.run("fetch", "--force", remote, ref+":"+incoming); err != nil {
			return nil, fmt.Errorf("git: fetch %s from the remote %s: %w", ref, remote, err)
		}
		err = take(incoming, ref)
		_, _ = r.run("update-ref", "-d", incoming)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PushLaneResults publishes the platform's ref. When the remote has moved, the
// two are merged: a commit both noted keeps every lane, and of a lane both ran
// the later run, or on a tie the one that did not pass.
func (r *Repo) PushLaneResults(remote, platform string) error {
	ref, err := domain.LaneNotesRef(platform)
	if err != nil {
		return err
	}
	// --no-verify as for every push of warden's own: no hook gates notes.
	push := func() error {
		_, err := r.run("push", "--no-verify", remote, ref+":"+ref)
		return err
	}
	rejected := push()
	if rejected == nil {
		return nil
	}
	incoming, err := scratchNotesRef()
	if err != nil {
		return err
	}
	if _, err := r.run("fetch", "--force", remote, ref+":"+incoming); err != nil {
		return fmt.Errorf("git: push of %s rejected (%v), and the remote's could not be fetched: %w", ref, rejected, err)
	}
	defer func() { _, _ = r.run("update-ref", "-d", incoming) }()
	if err := r.updateNotes(ref, func(scratch string) error { return r.mergeLaneNotes(scratch, incoming) }); err != nil {
		return fmt.Errorf("git: push of %s rejected (%v), and it could not be merged with the remote's: %w", ref, rejected, err)
	}
	if err := push(); err != nil {
		return fmt.Errorf("git: push of %s still rejected after merging with the remote: %w", ref, err)
	}
	return nil
}

// mergeLaneNotes merges incoming into ours, a ref only this call uses.
func (r *Repo) mergeLaneNotes(ours, incoming string) error {
	mine, err := r.noteIDs(ours)
	if err != nil {
		return err
	}
	theirs, err := r.noteIDs(incoming)
	if err != nil {
		return err
	}
	for sha, id := range theirs {
		if mine[sha] == "" || mine[sha] == id {
			continue // git takes these over by itself
		}
		runs, err := r.laneRuns(ours, sha)
		if err != nil {
			return err
		}
		other, err := r.laneRuns(incoming, sha)
		if err != nil {
			return err
		}
		for lane := range other {
			if _, ok := runs[lane]; !ok || supersedes(other[lane], runs[lane]) {
				runs[lane] = other[lane]
			}
		}
		if err := r.addLaneNote(ours, sha, runs); err != nil {
			return err
		}
	}
	// What is still in conflict is resolved above: ours holds both sides.
	_, err = r.run("notes", "--ref="+ours, "merge", "-s", "ours", incoming)
	return err
}

// supersedes reports whether a, not b, is what a lane's commit stands at.
// Timestamps are RFC 3339 in UTC, so they compare as text.
func supersedes(a, b domain.RunRecord) bool {
	if a.Timestamp != b.Timestamp {
		return a.Timestamp > b.Timestamp
	}
	return a.LaneVerdict != domain.LanePassed && b.LaneVerdict == domain.LanePassed
}
