package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/service"
)

// byHandHint explains the exit of a gate by hand that nobody watches: a script
// may rely on the note being published, and must not take silence for that.
const byHandHint = "warden: exit 4, because this gate got no ref list from git, ran without a terminal, and its note stays in this clone. " +
	"--local: only the check was wanted (exit 0). --publish: publish the note and the commit, but no branch. " +
	"--attest-only: the same for CI."

// passRefsOn is how a hook that runs warden hands git's list of refs on.
const passRefsOn = "git writes the list of refs to the hook's stdin, and warden must get it: " +
	"in Lefthook set `use_stdin: true` for the job, and let a wrapper script leave stdin alone."

// askRemoteTimeout bounds the one question to the remote after such a gate.
const askRemoteTimeout = 30 * time.Second

// keptLocal reports whether res is a passed gate by hand that published
// nothing, as it should: its note stays in the clone, or was withheld.
func keptLocal(res application.RunResult) bool {
	return res.ByHand && res.Outcome == domain.OutcomePassed && !res.PublishFailed &&
		(res.Provenance == "local" || res.NoteWithheld)
}

// startedByGit reports whether git started this hook: git sets GIT_PREFIX for
// it, a shell does not. Inside a gate's step (WARDEN_HOOK) the variable belongs
// to the outer push.
func startedByGit() bool {
	_, fromGit := os.LookupEnv("GIT_PREFIX")
	return fromGit && os.Getenv("WARDEN_HOOK") == ""
}

// localExit is the exit status of a pre-push run. code stands, except for a
// passed gate that got no list of refs and so published nothing.
//
// When git started it, git pushes on exit 0. The list is empty when there is
// nothing to push, but also when the hook that runs warden does not pass it on.
// Only a commit the remote already has may then go on (ADR 0016 §1.4).
func localExit(ctx context.Context, repo *git.Repo, head string, res application.RunResult, local bool, code int, w io.Writer) int {
	switch {
	case !keptLocal(res):
		return code
	case startedByGit():
		ctx, cancel := context.WithTimeout(ctx, askRemoteTimeout)
		defer cancel()
		pushed, err := repo.OnRemoteBranch(ctx, service.DefaultRemote, head)
		notice, code := lostRefs(service.DefaultRemote, short(head), pushed, rewrites(repo), err, local)
		_, _ = fmt.Fprintln(w, "warden: git started this gate but named no branch to push. "+notice)
		return code
	case local || isInteractive():
		return 0
	case !res.NoteWithheld:
		_, _ = fmt.Fprintln(w, byHandHint)
	}
	return code
}

// rewrites reports whether the current branch does not fast-forward its
// counterpart on the remote. It only words a notice, so an error is a no.
func rewrites(repo *git.Repo) bool {
	branch, err := repo.CurrentBranch()
	if err != nil || branch == "" {
		return false
	}
	yes, err := repo.PushRewritesHistory(service.DefaultRemote, branch)
	return err == nil && yes
}

// lostRefs decides about a push whose list of refs is empty, and says why.
func lostRefs(remote, commit string, pushed, rewritten bool, err error, local bool) (notice string, code int) {
	switch {
	case local:
		return "The push goes on because of --local, and no note was published.", 0
	case pushed:
		return fmt.Sprintf("%s is already on %s, so there was nothing to push. If you did push another branch, it was not checked: %s", commit, remote, passRefsOn), 0
	}
	where := fmt.Sprintf("%s is not on %s yet", commit, remote)
	switch {
	case rewritten:
		return fmt.Sprintf("Your branch does not fast-forward the one on %s, and git leaves such a branch out unless you force the push. "+
			"Nothing was pushed (exit 4). To replace the branch there, run `git push --force-with-lease`; otherwise take its commits over first. "+
			"If you did force it, the list got lost. %s", remote, passRefsOn), exitProvenanceIncomplete
	case err != nil:
		where = fmt.Sprintf("%s could not be asked whether it has %s (%v)", remote, commit, err)
	}
	return where + ". The push is stopped (exit 4): its commit could go out without a published note. " +
		"Either there was nothing to push, or the list got lost. " + passRefsOn, exitProvenanceIncomplete
}

// dryRunUnknown says that a push may be a dry run without warden knowing it.
// The push goes on as before: stopping it would stop every push where git's
// process cannot be read. On a system where none can be, the README says so
// once instead of every push.
func dryRunUnknown(err error, w io.Writer) {
	if err == nil || errors.Is(err, errors.ErrUnsupported) {
		return
	}
	_, _ = fmt.Fprintf(w, "warden: cannot see whether this is a dry run (%v). If it is one, warden publishes all the same; `git push --dry-run --no-verify` starts no hook.\n", err)
}
