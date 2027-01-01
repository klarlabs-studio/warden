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

// WriteLaneResult adds rec to its lane's runs of sha on the machine platform.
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
		runs[rec.Lane] = domain.CurrentLaneRuns(append([]domain.RunRecord{rec}, runs[rec.Lane]...))
		return r.addLaneNote(scratch, sha, runs)
	})
}

// ReadLaneResults are the newest runs the platform's ref holds for sha, by
// lane.
func (r *Repo) ReadLaneResults(sha, platform string) (map[string]domain.RunRecord, error) {
	ref, err := domain.LaneNotesRef(platform)
	if err != nil {
		return nil, err
	}
	runs, err := r.laneRuns(ref, sha)
	if err != nil {
		return nil, err
	}
	newest := map[string]domain.RunRecord{}
	for lane, of := range runs {
		if len(of) > 0 {
			newest[lane] = of[0]
		}
	}
	return newest, nil
}

// laneRuns reads sha's note in notes. No note is no runs; one this warden
// does not know is kept: domain.ErrNewerNote.
func (r *Repo) laneRuns(notes, sha string) (map[string][]domain.RunRecord, error) {
	content, _, _, found, err := r.noteContentIn(notes, sha)
	if err != nil || !found {
		return map[string][]domain.RunRecord{}, err
	}
	var note domain.LaneResults
	if err := json.Unmarshal(content, &note); err != nil {
		return nil, fmt.Errorf("git: read the lane results of %s: %w", sha, err)
	}
	if note.Schema != domain.LaneSchema {
		return nil, domain.ErrNewerNote
	}
	if note.Runs == nil {
		note.Runs = map[string][]domain.RunRecord{}
	}
	return note.Runs, nil
}

func (r *Repo) addLaneNote(notes, sha string, runs map[string][]domain.RunRecord) error {
	payload, err := json.Marshal(domain.LaneResults{Schema: domain.LaneSchema, Runs: runs})
	if err != nil {
		return fmt.Errorf("git: marshal lane results: %w", err)
	}
	_, err = r.run("notes", "--ref="+notes, "add", "-f", "-m", string(payload), sha)
	return err
}

// LaneResultsEverywhere are the runs of lane every machine platform's ref
// holds for sha, in this clone and on the remote. A remote that cannot be
// asked is an error, for it may hold a later run that did not pass.
func (r *Repo) LaneResultsEverywhere(remote, sha, lane string) ([]domain.RunRecord, error) {
	const prefix = "refs/notes/warden-lane/"
	var out []domain.RunRecord
	take := func(notes string) error {
		runs, err := r.laneRuns(notes, sha)
		out = append(out, runs[lane]...)
		return err
	}
	local, err := r.run("for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	for _, ref := range strings.Fields(local) {
		if err := take(ref); err != nil {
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
		err = take(incoming)
		_, _ = r.run("update-ref", "-d", incoming)
		if err != nil {
			return nil, err
		}
	}
	return domain.CurrentLaneRuns(out), nil
}

// PushLaneResults publishes the platform's ref. When the remote has moved, the
// two are merged: a commit both noted keeps every lane, and of each the runs
// of both that still stand.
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
			runs[lane] = domain.CurrentLaneRuns(append(runs[lane], other[lane]...))
		}
		if err := r.addLaneNote(ours, sha, runs); err != nil {
			return err
		}
	}
	// What is still in conflict is resolved above: ours holds both sides.
	_, err = r.run("notes", "--ref="+ours, "merge", "-s", "ours", incoming)
	return err
}
