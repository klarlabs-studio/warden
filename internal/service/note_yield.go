package service

import (
	"fmt"
	"os"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// noteYields decides a conflict between this clone's note and the remote's for
// one commit. Ours gives way only if it is a re-attestation, which rests on
// another commit's run, and the remote's proves the commit by itself or as a
// re-attestation that holds. Two gates of one commit stay a conflict: each is a
// record of a run that happened.
func (s *Service) noteYields(c git.NoteConflict) bool {
	return c.OursRec.ReattestedFrom != "" && s.provenByTrusted(c.Commit, c.TheirsRec)
}

// provenByTrusted reports whether rec is a full proof of commit signed by a
// key on the roster, or by this machine's key where there is no roster.
func (s *Service) provenByTrusted(commit string, rec *domain.RunRecord) bool {
	trust, err := s.reattestSourceSet()
	if err != nil || !trust.Judges() || rec.IsExternal() || !rec.FullScope() || len(rec.NotRechecked) > 0 ||
		!rec.Attests(commit) || !rec.SignedValidlyByAny(s.keysFor(commit, rec, trust)) {
		return false
	}
	switch {
	case rec.ReattestedFrom == "":
		return true
	case rec.IsPlainReattest():
		scoped, _ := s.notRecheckedWhy(commit, rec, nil)
		return len(scoped) == 0 && s.carriedOriginalHolds(commit, rec, s.anchorJudge(trust))
	default:
		return len(s.reattestRecheckObstacles(commit, rec)) == 0
	}
}

// noteYielded says which note was replaced: the run it records did happen.
func (s *Service) noteYielded(c git.NoteConflict) {
	if s.yielded == nil {
		s.yielded = map[string]string{}
	}
	s.yielded[c.Commit] = c.OursID
	_, _ = fmt.Fprintf(os.Stderr, "warden: the remote has another valid note for %s, so this clone took it in place of its own, "+
		"which was only a re-attestation (`git cat-file -p %s` still shows it)\n", shortSHA(c.Commit), c.OursID)
}
