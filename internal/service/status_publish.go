package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// StatusPoster posts one commit status to a repository named explicitly
// (ADR 0015 §2.2).
type StatusPoster interface {
	PublishStatusTo(ctx context.Context, repo domain.ForgeRepo, sha, state, statusContext, description string) error
}

// StatusPublishOptions is one `warden status publish`.
type StatusPublishOptions struct {
	// Commit is the commit whose note the status mirrors.
	Commit string
	// Remote is the git remote whose repository holds the note and gets
	// the status; empty means DefaultRemote.
	Remote string
	// Keys are the pinned signer keys or fingerprints. Never the roster:
	// the checkout may be the change under test. Retired keys come pinned
	// through WithPinnedRetiredKeys.
	Keys []string
	// MinProfiles is --min-profile, passed through to the verdict.
	MinProfiles []domain.ComplianceProfile
	// TrustedAnchor pins the commit `status:` is read from (a full id), in
	// place of the remote default branch's current tip.
	TrustedAnchor string
}

// StatusPublishOutcome is how a status publish ended.
type StatusPublishOutcome string

const (
	// StatusPublishPosted: success posted, and the remote note was unchanged
	// after posting.
	StatusPublishPosted StatusPublishOutcome = "posted"
	// StatusPublishRefused: a check refused; nothing was posted.
	StatusPublishRefused StatusPublishOutcome = "refused"
	// StatusPublishForgeRefused: the forge refused the success post.
	StatusPublishForgeRefused StatusPublishOutcome = "forge-refused"
	// StatusPublishNoteChanged: the note changed while success was posted,
	// and error was posted over it.
	StatusPublishNoteChanged StatusPublishOutcome = "note-changed"
	// StatusPublishStale: the note changed, and posting error failed too:
	// the success stays, and is stale.
	StatusPublishStale StatusPublishOutcome = "note-changed-success-stale"
	// StatusPublishPostUnknown: the success post got no definite answer (it
	// was cut off, or failed without a 4xx: a 5xx, a lost connection), so
	// whether it reached the forge is unknown; the note was unchanged when
	// read again, so a success that landed is right.
	StatusPublishPostUnknown StatusPublishOutcome = "post-unknown"
)

// StatusPublishResult says what a status publish did, and why.
type StatusPublishResult struct {
	Outcome StatusPublishOutcome
	Commit  string
	Repo    domain.ForgeRepo
	// Context is the status name posted under, read from the trusted base.
	Context string
	// Base is the commit `status:` was read from, and BaseSource where that
	// commit came from: "caller" or "remote HEAD".
	Base, BaseSource string
	// NoteBlob is the remote note the verdict judged.
	NoteBlob string
	// Refusals names every check that refused, when Outcome is refused.
	Refusals []string
	// Notices are facts the caller should know about a post, such as the
	// commit asking for another status name than the one posted.
	Notices []string
	// Detail is the forge's or git's own words for a failure, for a person.
	Detail string
	// NoteNow describes the remote note after posting when it changed.
	NoteNow string
}

// StatusPoster is the forge this service posts statuses with.
func (s *Service) StatusPoster() StatusPoster { return s.forge }

// StatusChangedDescription is the description of the error status posted
// over a success whose note changed while it was posted (ADR 0015 §2.3).
const StatusChangedDescription = "the warden note changed while the status was posted"

// PublishStatus posts warden/gate success for a commit whose note is on the
// remote and passes every check of ADR 0015 §2, then reads the remote note
// again and posts error over the success if it changed (§2.3).
//
// It writes nothing to any remote (§2.1). What it reads from the remote it
// fetches into refs of its own under git.PrivateRefPrefix, one per fetch,
// and deletes them on every way out, failure and cancellation included.
//
// An error is a bad invocation or a failure before any check could run; a
// check that refuses is a result with Outcome StatusPublishRefused.
func (s *Service) PublishStatus(ctx context.Context, opts StatusPublishOptions, poster StatusPoster) (StatusPublishResult, error) {
	// One place for redaction, so no path can miss it (#523 review): --remote
	// may be a URL, and both it and the URL git resolved can carry a token.
	// Every text of the result, and the error, is scrubbed of their user info.
	var url string
	res, err := s.publishStatus(ctx, opts, poster, &url)
	secrets := []string{opts.Remote, url}
	scrub := func(xs []string) {
		for i := range xs {
			xs[i] = git.Redact(xs[i], secrets...)
		}
	}
	scrub(res.Refusals)
	scrub(res.Notices)
	res.Detail = git.Redact(res.Detail, secrets...)
	res.NoteNow = git.Redact(res.NoteNow, secrets...)
	if err != nil {
		err = errors.New(git.Redact(err.Error(), secrets...))
	}
	return res, err
}

// publishStatus is PublishStatus before redaction; it reports the URL it
// resolved through url.
func (s *Service) publishStatus(ctx context.Context, opts StatusPublishOptions, poster StatusPoster, url *string) (StatusPublishResult, error) {
	if opts.TrustedAnchor != "" && !git.IsObjectID(opts.TrustedAnchor) {
		return StatusPublishResult{}, fmt.Errorf("the trusted anchor %q is not a full object id", opts.TrustedAnchor)
	}
	if len(opts.Keys) == 0 && len(s.retired) == 0 {
		return StatusPublishResult{}, errors.New("status publish needs a pinned --key or --retired-key: the roster in the checkout never vouches for it")
	}
	if poster == nil {
		return StatusPublishResult{}, errors.New("status publish: no forge")
	}
	remote := opts.Remote
	if remote == "" {
		remote = s.remote
	}
	sha, err := s.resolveCommit(opts.Commit)
	if err != nil {
		return StatusPublishResult{}, err
	}
	lim := defaultStatusLimits
	if s.statusLimits != nil {
		lim = *s.statusLimits
	}
	p := &statusPublish{s: s, ctx: ctx, lim: lim, res: StatusPublishResult{Commit: sha}}
	res, err := p.run(remote, opts, poster)
	*url = p.url
	// A private ref that could not be deleted is not a failure of the
	// publish; it is named, so it can be deleted by hand.
	res.Notices = append(res.Notices, p.releaseAll()...)
	return res, err
}

// statusPublish is one PublishStatus: what it has read, and the private refs
// it must release.
type statusPublish struct {
	s        *Service
	ctx      context.Context
	lim      statusLimits
	res      StatusPublishResult
	url      string
	releases []func() error
}

// releaseAll deletes every private ref this run fetched into, and says which
// stayed.
func (p *statusPublish) releaseAll() []string {
	var stayed []string
	for _, release := range p.releases {
		if err := release(); err != nil {
			stayed = append(stayed, err.Error()+"; it holds only fetched objects, and git update-ref --no-deref -d deletes it")
		}
	}
	return stayed
}

func (p *statusPublish) refuse(why ...string) (StatusPublishResult, error) {
	p.res.Outcome = StatusPublishRefused
	p.res.Refusals = append(p.res.Refusals, why...)
	return p.res, nil
}

// statusLimits bound each network call, so a remote or forge that hangs
// cannot hang the caller (a CI job). net is each ls-remote and fetch before
// the post; post is the success post; confirm is the re-read after it, and
// again the error post, each on its own.
type statusLimits struct {
	net, post, confirm time.Duration
}

var defaultStatusLimits = statusLimits{net: 2 * time.Minute, post: 30 * time.Second, confirm: 30 * time.Second}

// withStatusLimits is s with other limits, for tests.
func (s *Service) withStatusLimits(l statusLimits) *Service {
	c := *s
	c.statusLimits = &l
	return &c
}

// netCtx is the context of one network call before the post.
func (p *statusPublish) netCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(p.ctx, p.lim.net)
}

// detachedCtx is the context of one call after a post was attempted: the
// success may be on the forge, so it must be confirmed even when the run
// was interrupted. It is not cancelled with the run, only by its own limit.
func (p *statusPublish) detachedCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(p.ctx), p.lim.confirm)
}

// lsRemote is LsRemote under ctx.
func (p *statusPublish) lsRemote(ctx context.Context, refs ...string) (map[string]string, error) {
	return p.s.repo.LsRemote(ctx, p.url, refs...)
}

// fetch fetches oid from the remote into a private ref released at the end.
func (p *statusPublish) fetch(ctx context.Context, oid string) error {
	_, release, err := p.s.repo.FetchPrivate(ctx, p.url, oid)
	if err != nil {
		return err
	}
	p.releases = append(p.releases, release)
	return nil
}

func (p *statusPublish) run(remote string, opts StatusPublishOptions, poster StatusPoster) (StatusPublishResult, error) {
	sha := p.res.Commit
	url, err := p.s.repo.RemoteFetchURL(remote)
	if err != nil {
		return p.refuse(fmt.Sprintf("remote %q: %v", remote, err))
	}
	p.url = url // known now, so every message after this is scrubbed of it
	repo, ok := domain.ParseForgeRepo(url)
	if !ok {
		// The URL itself is not repeated: an https remote can carry a token.
		return p.refuse(fmt.Sprintf("the URL of remote %q names no forge repository (owner/name on an ssh or https host), so the status would have no certain place to go", remote))
	}
	// get-url applied url.<base>.insteadOf once; git applies it again to
	// every address it is handed. Only an address git reads as itself keeps
	// the note, status: and the post in one repository (#523 review).
	same, err := p.s.repo.ResolvesToItself(url)
	if err != nil {
		return p.refuse(fmt.Sprintf("the address of remote %q cannot be resolved: %v", remote, err))
	}
	if !same {
		return p.refuse(fmt.Sprintf("git rewrites the address of remote %q a second time (url.<base>.insteadOf), so the note would be read from another repository than the one the status goes to", remote))
	}
	p.url, p.res.Repo = url, repo

	// One ls-remote for everything this run reads from the remote, so the
	// tip, the notes and the merge ref are one moment's answer.
	mergeRef := git.MergeRefPrefix + sha
	ctx, cancel := p.netCtx()
	refs, err := p.lsRemote(ctx, "HEAD", git.NotesRef, mergeRef)
	cancel()
	if err != nil {
		return p.refuse(fmt.Sprintf("the remote %s cannot be read: %v", repo.Slug(), err))
	}

	if why := p.readStatusConfig(opts.TrustedAnchor, refs["HEAD"]); why != "" {
		return p.refuse(why)
	}

	// §2.4: a merge result (ADR 0012) is on no branch. Its note does not say
	// it is one; the ref the run publishes beside it does. That ref is a
	// sign, not a proof: anyone who can push can delete it.
	if refs[mergeRef] != "" {
		return p.refuse(fmt.Sprintf("the remote holds %s: this is a merge result (a named-commit run, ADR 0012), which is on no branch and gets no status", mergeRef))
	}

	notes := refs[git.NotesRef]
	if notes == "" {
		return p.refuse("the remote holds no warden notes (" + git.NotesRef + ")")
	}
	ctx, cancel = p.netCtx()
	err = p.fetch(ctx, notes)
	cancel()
	if err != nil {
		return p.refuse(fmt.Sprintf("the remote's notes %s cannot be fetched: %v", shortSHA(notes), err))
	}
	obj, blob, err := p.s.repo.ReadNoteAt(notes, sha)
	if err != nil {
		return p.refuse(fmt.Sprintf("the remote's note for %s cannot be read: %v", shortSHA(sha), err))
	}
	if obj == nil {
		return p.refuse(fmt.Sprintf("the remote holds no warden note for %s; publish the note first", shortSHA(sha)))
	}
	p.res.NoteBlob = blob
	if why := p.judge(obj.Record, opts); len(why) > 0 {
		return p.refuse(why...)
	}

	// From here on the success may be on the forge.
	postCtx, cancelPost := context.WithTimeout(p.ctx, p.lim.post)
	err = poster.PublishStatusTo(postCtx, repo, sha, "success", p.res.Context, statusPublishDescription(obj.Record, blob))
	cut := postCtx.Err() != nil
	cancelPost()
	switch {
	case err != nil && !cut && errors.Is(err, domain.ErrForgeRejected):
		// A definite 4xx answer: the status did not land.
		p.res.Outcome, p.res.Detail = StatusPublishForgeRefused, err.Error()
		return p.res, nil
	case err != nil && cut:
		// Cancelled or past its limit: the forge may have taken it. Not a
		// refusal; confirm it like a post that answered.
		p.res.Detail = "the success post was cut off (" + err.Error() + "); whether it reached the forge is unknown"
		return p.confirm(poster, notes, blob, true)
	case err != nil:
		// A 5xx, a lost connection: no definite answer, so the success may
		// have landed (#523 review).
		p.res.Detail = "the forge gave no definite answer to the success post (" + err.Error() + "); whether it landed is unknown"
		return p.confirm(poster, notes, blob, true)
	}
	return p.confirm(poster, notes, blob, false)
}

// readStatusConfig reads status: from the trusted base (§2.6): the commit
// the caller pinned, or the remote default branch's tip as the remote
// reports it now, fetched fresh. Never a local ref, never the commit's own
// configuration or its merge base. It returns why it refuses, or "".
func (p *statusPublish) readStatusConfig(pinned, tip string) string {
	base, source := pinned, "caller"
	if pinned == "" {
		if tip == "" {
			return "the remote's default branch (HEAD) cannot be read, so there is no trusted base to read status: from; a local ref or the commit's own base never stands in for it"
		}
		base, source = tip, "remote HEAD"
	}
	if _, found, err := p.s.repo.CommitAt(base); err != nil || !found || pinned == "" {
		ctx, cancel := p.netCtx()
		err := p.fetch(ctx, base)
		cancel()
		if err != nil {
			return fmt.Sprintf("the trusted base %s cannot be fetched from the remote: %v", shortSHA(base), err)
		}
	}
	cfg, _, err := p.s.configurationAt(base)
	if err != nil {
		return fmt.Sprintf("the configuration at the trusted base %s cannot be read: %v", shortSHA(base), err)
	}
	p.res.Base, p.res.BaseSource = base, source
	if !cfg.Status.IsEnabled() {
		return fmt.Sprintf("the trusted base %s (%s) does not enable status:; a commit's own .warden.yaml never turns it on", shortSHA(base), source)
	}
	p.res.Context = cfg.Status.StatusContext()
	if own, _, err := p.s.configurationAt(p.res.Commit); err == nil && own.Status.IsEnabled() && own.Status.StatusContext() != p.res.Context {
		p.res.Notices = append(p.res.Notices, fmt.Sprintf("the commit's own .warden.yaml asks for status %q; posted under the trusted base's %q instead", own.Status.StatusContext(), p.res.Context))
	}
	return ""
}

// judge is §2.4 and §2.5 on the remote's record: what a full gate of this
// commit would say, or why not.
func (p *statusPublish) judge(rec *domain.RunRecord, opts StatusPublishOptions) []string {
	sha := p.res.Commit
	var why []string
	if rec.Scope != nil && !rec.FullScope() {
		why = append(why, "the note records an affected scope: a partial check is not a gate")
	}
	if rec.IsExternal() {
		why = append(why, "the note attests an external CI run (ADR 0003): a weaker claim than a warden gate")
	}
	if rec.ReattestedFrom != "" {
		why = append(why, fmt.Sprintf("the note is re-attested from %s: it vouches through another commit's run, which is not a gate of this commit", shortSHA(rec.ReattestedFrom)))
	}
	if len(why) > 0 {
		return why
	}
	v := p.s.judgeRecord(sha, rec, ExternalReject, opts.Keys)
	applyConformance(&v, opts.MinProfiles)
	if v.Validated {
		return nil
	}
	switch {
	case rec.NewerFormat:
		why = append(why, domain.DefectNewerFormat)
	case !rec.Attests(sha):
		why = append(why, "the note does not attest "+shortSHA(sha))
	case v.Signed && !v.SignatureValid:
		why = append(why, "the note's signature does not verify")
	case !v.Signed:
		why = append(why, "the note is not signed")
	case !v.Trusted:
		why = append(why, fmt.Sprintf("the note is signed by %s, which is not trusted here: pin it with --key, or a retired key with --retired-key", v.Signer))
	}
	why = append(why, v.RequirementFailures...)
	why = append(why, v.RecheckWhy...)
	if len(why) == 0 {
		why = append(why, "verify does not validate the note")
	}
	return why
}

// confirm is §2.3: read the remote note again. Unchanged, the success
// stands. Changed or gone, post error under the same context; if that fails
// too, the success stays and the result says it is stale.
//
// unknown says the success post was cut off: unchanged, the outcome is then
// StatusPublishPostUnknown, not posted. Both calls run detached from the
// run's context, each under its own limit.
func (p *statusPublish) confirm(poster StatusPoster, notes, blob string, unknown bool) (StatusPublishResult, error) {
	readCtx, cancelRead := p.detachedCtx()
	now, changed := p.noteNow(readCtx, notes, blob)
	cancelRead()
	if !changed {
		p.res.Outcome = StatusPublishPosted
		if unknown {
			p.res.Outcome = StatusPublishPostUnknown
		}
		return p.res, nil
	}
	p.res.NoteNow = now
	errCtx, cancelErr := p.detachedCtx()
	defer cancelErr()
	if err := poster.PublishStatusTo(errCtx, p.res.Repo, p.res.Commit, "error", p.res.Context, StatusChangedDescription); err != nil {
		p.res.Outcome, p.res.Detail = StatusPublishStale, err.Error()
		return p.res, nil
	}
	p.res.Outcome = StatusPublishNoteChanged
	return p.res, nil
}

// noteNow reads the remote's note for the commit again and says whether it
// is still blob. A note that cannot be read again is not known to be
// unchanged, so it counts as changed: the status must never stand on a
// check that could not be repeated.
func (p *statusPublish) noteNow(ctx context.Context, notes, blob string) (now string, changed bool) {
	mergeRef := git.MergeRefPrefix + p.res.Commit
	refs, err := p.lsRemote(ctx, git.NotesRef, mergeRef)
	if err != nil {
		return "could not be read again: " + err.Error(), true
	}
	// A merge ref that appeared since the check makes this a named-commit
	// run after all (§2.4), which gets no status (#523 review).
	if refs[mergeRef] != "" {
		return "the remote now holds " + mergeRef + ": a merge result, which gets no status", true
	}
	current := refs[git.NotesRef]
	switch current {
	case "":
		return "gone: the remote holds no warden notes", true
	case notes:
		return "", false
	}
	if err := p.fetch(ctx, current); err != nil {
		return "could not be fetched again: " + err.Error(), true
	}
	obj, again, err := p.s.repo.ReadNoteAt(current, p.res.Commit)
	switch {
	case err != nil:
		return "could not be read again: " + err.Error(), true
	case obj == nil:
		return "gone: the remote holds no note for " + shortSHA(p.res.Commit), true
	case again != blob:
		return "replaced by note " + again, true
	}
	return "", false
}

// statusPublishDescription names what the status mirrors: the note judged,
// its signer and, when it has one, its profile.
func statusPublishDescription(rec *domain.RunRecord, blob string) string {
	parts := []string{"full gate, warden note " + shortSHA(blob)}
	if fp := rec.SignerFingerprint(); fp != "" {
		parts = append(parts, "signed "+shortSHA(fp))
	}
	if rec.Profile != nil && rec.Profile.Name != "" {
		parts = append(parts, fmt.Sprintf("profile %s@%d", rec.Profile.Name, rec.Profile.Version))
	}
	return strings.Join(parts, "; ")
}
