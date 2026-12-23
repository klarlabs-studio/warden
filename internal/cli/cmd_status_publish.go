package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/service"
)

// statusRetiredKeyUsage is --retired-key for status publish: the commit key's
// rule, as verify applies it (#503).
const statusRetiredKeyUsage = "a retired signer, repeatable, pinned as <fingerprint>@<full commit id of its last_signed> (ADR 0014 §3, #503): " +
	"a note it signed is accepted only on its last_signed or an ancestor of it, read hash-verified. It is a pin like --key"

// cmdStatusPublish is `warden status publish` (ADR 0015 §2): post the
// warden/gate status for a commit whose note is already on the remote.
func cmdStatusPublish(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status publish", flag.ContinueOnError)
	fs.SetOutput(stderr)
	commit := fs.String("commit", "", "the commit whose note the status mirrors (required)")
	remote := fs.String("remote", service.DefaultRemote, "the remote whose repository holds the note and gets the status; its fetch URL must name a forge repository")
	keys := fs.String("key", "", "comma-separated trusted signer key(s) or fingerprint(s); the note must be signed by one. The roster in the checkout is never read")
	minProfile := fs.String("min-profile", "", "also require conformance to this compliance profile (permissive, standard, strict), as verify --min-profile does")
	trustedAnchor := fs.String("trusted-anchor", "", "the full id of the commit status: is read from, in place of the remote default branch's current tip; read hash-verified")
	var retired retiredKeyPins
	fs.Var(&retired, "retired-key", statusRetiredKeyUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if rejectExtraArgs(fs, stderr, "status publish", "") {
		return 2
	}
	switch {
	case *commit == "":
		_, _ = fmt.Fprintln(stderr, "warden: status publish needs --commit")
		return 2
	case len(splitList(*keys)) == 0 && len(retired) == 0:
		_, _ = fmt.Fprintln(stderr, "warden: status publish needs a pinned --key (or --retired-key): the roster in the checkout never vouches for a status")
		return 2
	case *trustedAnchor != "" && !git.IsObjectID(*trustedAnchor):
		_, _ = fmt.Fprintln(stderr, "warden: --trusted-anchor needs a full object id, not a revision: "+*trustedAnchor)
		return 2
	}
	var mins []domain.ComplianceProfile
	if *minProfile != "" {
		p, err := domain.ParseComplianceProfile(*minProfile)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "warden: invalid --min-profile: %v\n", err)
			return 2
		}
		mins = append(mins, p)
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	// Interrupted, the run returns through its deferred cleanup, so the
	// private refs it fetched into are deleted on cancellation too.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := svc.WithPinnedRetiredKeys(retired).PublishStatus(ctx, service.StatusPublishOptions{
		Commit: *commit, Remote: *remote, Keys: splitList(*keys), MinProfiles: mins, TrustedAnchor: *trustedAnchor,
	}, svc.StatusPoster())
	if err != nil {
		return fail(stderr, err)
	}
	return reportStatusPublish(res, stdout, stderr)
}

// reportStatusPublish prints what a status publish did and returns its exit
// code (ADR 0015 §2.7): 0 only when success was posted and the note was
// unchanged after posting.
func reportStatusPublish(res service.StatusPublishResult, stdout, stderr io.Writer) int {
	where := res.Repo.Host + "/" + res.Repo.Slug()
	switch res.Outcome {
	case service.StatusPublishPosted:
		_, _ = fmt.Fprintf(stdout, "warden: posted %s success for %s to %s (note %s; status: read from %s, %s)\n",
			res.Context, short(res.Commit), where, short(res.NoteBlob), short(res.Base), res.BaseSource)
		printStatusNotices(stdout, res.Notices)
		return 0
	case service.StatusPublishRefused:
		_, _ = fmt.Fprintf(stderr, "warden: status NOT posted for %s:\n", short(res.Commit))
		for _, why := range res.Refusals {
			_, _ = fmt.Fprintf(stderr, "  - %s\n", why)
		}
	case service.StatusPublishForgeRefused:
		_, _ = fmt.Fprintf(stderr, "warden: the forge refused %s for %s in %s: %s\n", res.Context, short(res.Commit), where, res.Detail)
	case service.StatusPublishNoteChanged:
		_, _ = fmt.Fprintf(stderr, "warden: the warden note for %s changed while %s was posted (%s); posted error over the success. Gate the commit again.\n",
			short(res.Commit), res.Context, res.NoteNow)
		if res.Detail != "" {
			_, _ = fmt.Fprintf(stderr, "warden: %s\n", res.Detail)
		}
	case service.StatusPublishPostUnknown:
		_, _ = fmt.Fprintf(stderr, "warden: the post of %s success for %s in %s ended without a definite answer: %s. "+
			"The note was read again and is unchanged, so a success that landed is right; run the command again to be sure it is there.\n",
			res.Context, short(res.Commit), where, res.Detail)
	case service.StatusPublishStale:
		_, _ = fmt.Fprintf(stderr, "warden: STALE STATUS: %s success on %s in %s stays, but the note it mirrored changed (%s), and posting error over it failed: %s. "+
			"Overwrite it by hand or with a gate run of the commit; it is not retried.\n",
			res.Context, res.Commit, where, res.NoteNow, res.Detail)
	default:
		_, _ = fmt.Fprintf(stderr, "warden: status publish ended in an unknown state %q\n", res.Outcome)
	}
	printStatusNotices(stderr, res.Notices)
	return 1
}

// printStatusNotices prints the facts a caller should know whatever the
// outcome, such as a private ref that could not be deleted.
func printStatusNotices(w io.Writer, notices []string) {
	for _, n := range notices {
		_, _ = fmt.Fprintf(w, "warden: note: %s\n", n)
	}
}
