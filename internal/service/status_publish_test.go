package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

const (
	statusOn      = "status: { enabled: true }\n"
	statusOff     = "status: { enabled: false }\n"
	statusOnNamed = "status: { enabled: true, context: \"ci / Test\" }\n"
)

// publishRig is a checkout whose origin is a forge repository the tests
// control: origin's URL is git@github.com:acme/widget.git, and a fake ssh
// serves it from a bare repository on disk, so the command reads the remote
// through the same URL it maps to the forge repository.
type publishRig struct {
	t      *testing.T
	dir    string
	svc    *Service
	bare   string
	poster *fakePoster
	base   string // main's commit, the branch point
}

type post struct{ sha, state, context, description string }

// fakePoster records posts. failOn makes a post in that state fail; onPost
// runs after a post is recorded (and before it returns), as a forge call
// returning would.
type fakePoster struct {
	posts  []post
	repos  []domain.ForgeRepo
	failOn map[string]error
	onPost func(post)
}

func (f *fakePoster) PublishStatusTo(ctx context.Context, repo domain.ForgeRepo, sha, state, statusContext, description string) error {
	if err := ctx.Err(); err != nil {
		return err // gh would have been killed before it posted
	}
	if err := f.failOn[state]; err != nil {
		return err
	}
	p := post{sha, state, statusContext, description}
	f.posts = append(f.posts, p)
	f.repos = append(f.repos, repo)
	if f.onPost != nil {
		f.onPost(p)
	}
	return nil
}

func newPublishRig(t *testing.T, mainConfig string) *publishRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	dir, svc := newRepoSvc(t)
	root := t.TempDir()
	bare := filepath.Join(root, "acme", "widget.git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, bare, "init", "-q", "--bare", "-b", "main")
	ssh := filepath.Join(t.TempDir(), "fake-ssh")
	// The fake ssh counts its calls; FAKE_SSH_FAIL_FROM makes the n-th and
	// later fail, echoing what it was called with (the host argument carries
	// the URL's userinfo); FAKE_SSH_SLEEP makes it hang.
	script := `#!/bin/sh
n=$(cat "$FAKE_SSH_COUNT" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKE_SSH_COUNT"
if [ -n "$FAKE_SSH_FAIL_FROM" ] && [ "$n" -ge "$FAKE_SSH_FAIL_FROM" ]; then echo "ssh: connect to $*: refused" >&2; exit 255; fi
if [ -n "$FAKE_SSH_SLEEP" ]; then exec sleep "$FAKE_SSH_SLEEP"; fi
for last; do :; done
cmd=$(printf '%s' "$last" | sed "s#'/#'#")
cd "$FAKE_FORGE_ROOT" && eval "exec $cmd"
`
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}
	t.Setenv("FAKE_FORGE_ROOT", root)
	t.Setenv("FAKE_SSH_COUNT", filepath.Join(t.TempDir(), "count"))
	t.Setenv("FAKE_SSH_FAIL_FROM", "")
	t.Setenv("FAKE_SSH_SLEEP", "")
	t.Setenv("GIT_SSH_COMMAND", "'"+ssh+"'")
	gitIn(t, dir, "remote", "add", "origin", "git@github.com:acme/widget.git")
	r := &publishRig{t: t, dir: dir, svc: svc, bare: bare, poster: &fakePoster{}}
	r.base = r.commitConfig(mainConfig)
	gitIn(t, dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	return r
}

// commitConfig commits .warden.yaml with content and returns the commit.
func (r *publishRig) commitConfig(content string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, ".warden.yaml"), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	gitIn(r.t, r.dir, "add", ".warden.yaml")
	gitIn(r.t, r.dir, "commit", "-q", "--no-verify", "-m", "config")
	return gitIn(r.t, r.dir, "rev-parse", "HEAD")
}

// noted commits on the branch, notes it with rec (signed by this machine's
// key) after mutate, and publishes the branch and the notes.
func (r *publishRig) noted(mutate func(*domain.RunRecord)) string {
	r.t.Helper()
	c := commit(r.t, r.dir, r.svc, "change")
	rec := attestRecord(c, "run-"+c[:7])
	if mutate != nil {
		mutate(&rec)
	}
	r.writeNote(c, signAs(r.t, r.svc, rec))
	r.publish()
	return c
}

func (r *publishRig) writeNote(c string, rec domain.RunRecord) {
	r.t.Helper()
	if err := r.svc.Repo().WriteNote(c, rec); err != nil {
		r.t.Fatal(err)
	}
}

func (r *publishRig) publish() {
	r.t.Helper()
	gitIn(r.t, r.dir, "push", "-q", "--no-verify", "--force", "origin", "HEAD:refs/heads/feature", "refs/notes/warden:refs/notes/warden")
}

// advanceMain makes main on the remote move past the branch point with a
// new configuration, as a merged change would.
func (r *publishRig) advanceMain(config string) string {
	r.t.Helper()
	gitIn(r.t, r.dir, "checkout", "-q", "-b", "main-next", r.base)
	tip := r.commitConfig(config)
	gitIn(r.t, r.dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/main")
	gitIn(r.t, r.dir, "checkout", "-q", "feature")
	return tip
}

func (r *publishRig) key() string { return r.svc.signer.Fingerprint() }

func (r *publishRig) run(opts StatusPublishOptions) StatusPublishResult {
	r.t.Helper()
	return r.runWith(r.svc, opts)
}

func (r *publishRig) runWith(svc *Service, opts StatusPublishOptions) StatusPublishResult {
	r.t.Helper()
	return r.runCtx(context.Background(), svc, opts)
}

// runCtx runs with ctx, after the fake ssh's call count is reset, so
// FAKE_SSH_FAIL_FROM counts this run's calls alone.
func (r *publishRig) runCtx(ctx context.Context, svc *Service, opts StatusPublishOptions) StatusPublishResult {
	r.t.Helper()
	remoteBefore := gitIn(r.t, r.bare, "for-each-ref", "--format=%(refname) %(objectname)")
	if err := os.WriteFile(os.Getenv("FAKE_SSH_COUNT"), []byte("0"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	res, err := svc.PublishStatus(ctx, opts, r.poster)
	if err != nil {
		r.t.Fatalf("PublishStatus: %v", err)
	}
	// §2.1: no git writes to any remote, whatever the outcome.
	if after := gitIn(r.t, r.bare, "for-each-ref", "--format=%(refname) %(objectname)"); after != remoteBefore && r.poster.onPost == nil {
		r.t.Fatalf("the remote's refs changed:\n%s\nwas:\n%s", after, remoteBefore)
	}
	// §2.2: the private refs are gone, whatever the outcome.
	if left := gitIn(r.t, r.dir, "for-each-ref", "refs/warden/private/"); left != "" {
		r.t.Fatalf("private refs left behind:\n%s", left)
	}
	return res
}

func wantPublishPosted(t *testing.T, res StatusPublishResult, f *fakePoster, sha, context string) {
	t.Helper()
	if res.Outcome != StatusPublishPosted {
		t.Fatalf("outcome %s (%v %s), want posted", res.Outcome, res.Refusals, res.Detail)
	}
	if len(f.posts) != 1 || f.posts[0].state != "success" || f.posts[0].sha != sha || f.posts[0].context != context {
		t.Fatalf("posts %+v, want one success for %s under %q", f.posts, sha, context)
	}
	if want := (domain.ForgeRepo{Host: "github.com", Owner: "acme", Name: "widget"}); f.repos[0] != want {
		t.Fatalf("posted to %+v, want %+v", f.repos[0], want)
	}
}

func wantPublishRefused(t *testing.T, res StatusPublishResult, f *fakePoster, words string) {
	t.Helper()
	if res.Outcome != StatusPublishRefused {
		t.Fatalf("outcome %s, want refused (%s)", res.Outcome, words)
	}
	if len(f.posts) != 0 {
		t.Fatalf("a refused publish posted %+v", f.posts)
	}
	if !strings.Contains(strings.Join(res.Refusals, "\n"), words) {
		t.Fatalf("refusals %q do not say %q", res.Refusals, words)
	}
}

// The ordinary case: a full, trusted note on the remote; main enables
// status. One success, to the repository origin names, under main's name.
func TestPublishStatus_PostsForATrustedFullNoteOnTheRemote(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(func(rec *domain.RunRecord) { rec.Profile = &domain.ProfileRef{Name: "standard", Version: 1} })
	res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
	wantPublishPosted(t, res, r.poster, c, domain.DefaultStatusContext)
	if res.Base == "" || res.BaseSource != "remote HEAD" || res.NoteBlob == "" {
		t.Fatalf("result %+v: want the base and the note judged", res)
	}
	if !strings.Contains(r.poster.posts[0].description, "standard") {
		t.Errorf("description %q must name the note's profile", r.poster.posts[0].description)
	}
}

// One refusal per check (§2.2, §2.4, §2.6): each posts nothing and says why.
func TestPublishStatus_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *publishRig) (string, StatusPublishOptions)
		words string
	}{
		{"affected scope", func(r *publishRig) (string, StatusPublishOptions) {
			c := r.noted(func(rec *domain.RunRecord) { rec.Scope = scopeOf(domain.SelectionAffected) })
			return c, StatusPublishOptions{}
		}, "affected scope"},
		{"external run", func(r *publishRig) (string, StatusPublishOptions) {
			c := commit(r.t, r.dir, r.svc, "ext")
			r.writeNote(c, signAs(r.t, r.svc, externalRecord(c, "ext")))
			r.publish()
			return c, StatusPublishOptions{}
		}, "external"},
		{"re-attested", func(r *publishRig) (string, StatusPublishOptions) {
			c := r.noted(func(rec *domain.RunRecord) { rec.ReattestedFrom = r.base })
			return c, StatusPublishOptions{}
		}, "re-attested"},
		{"named commit (merge result)", func(r *publishRig) (string, StatusPublishOptions) {
			c := r.noted(nil)
			gitIn(r.t, r.dir, "push", "-q", "--no-verify", "origin", c+":refs/warden/merge/"+c)
			return c, StatusPublishOptions{}
		}, "merge result"},
		{"untrusted signer", func(r *publishRig) (string, StatusPublishOptions) {
			c := r.noted(nil)
			_, _, other := otherKey(r.t)
			return c, StatusPublishOptions{Keys: []string{other}}
		}, "not trusted"},
		{"no note on the remote", func(r *publishRig) (string, StatusPublishOptions) {
			r.noted(nil) // the remote has notes, just not this commit's
			c := commit(r.t, r.dir, r.svc, "local only")
			r.writeNote(c, signAs(r.t, r.svc, attestRecord(c, "local")))
			gitIn(r.t, r.dir, "push", "-q", "--no-verify", "origin", "HEAD:refs/heads/feature")
			return c, StatusPublishOptions{}
		}, "no warden note for"},
		{"a profile the note does not meet", func(r *publishRig) (string, StatusPublishOptions) {
			c := r.noted(nil)
			strict, err := domain.ParseComplianceProfile("strict")
			if err != nil {
				r.t.Fatal(err)
			}
			return c, StatusPublishOptions{MinProfiles: []domain.ComplianceProfile{strict}}
		}, "profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPublishRig(t, statusOn)
			c, opts := tc.setup(r)
			opts.Commit = c
			if opts.Keys == nil {
				opts.Keys = []string{r.key()}
			}
			wantPublishRefused(t, r.run(opts), r.poster, tc.words)
		})
	}
}

// The remote's note is the one judged, not the checkout's: a local note
// this run trusts earns nothing when the remote holds another.
func TestPublishStatus_JudgesTheRemoteNoteNotTheLocalOne(t *testing.T) {
	r := newPublishRig(t, statusOn)
	pub, priv, _ := otherKey(t)
	c := commit(t, r.dir, r.svc, "c")
	r.writeNote(c, sign(t, attestRecord(c, "stranger"), pub, priv))
	r.publish()
	gitIn(t, r.dir, "notes", "--ref=warden", "remove", c)
	r.writeNote(c, signAs(t, r.svc, attestRecord(c, "mine")))
	wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}}), r.poster, "not trusted")
}

// §2.6: the status name and enabled come from main's tip, fetched fresh,
// never from the commit. A commit asking for another name gets main's, and
// is told so; a commit turning status on where main has it off is refused.
func TestPublishStatus_StatusConfigComesFromMainNotTheCommit(t *testing.T) {
	t.Run("the commit names another check", func(t *testing.T) {
		r := newPublishRig(t, statusOn)
		r.commitConfig(statusOnNamed)
		c := r.noted(nil)
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		wantPublishPosted(t, res, r.poster, c, domain.DefaultStatusContext)
		if !strings.Contains(strings.Join(res.Notices, "\n"), "ci / Test") {
			t.Errorf("notices %q must say the commit asked for another name", res.Notices)
		}
	})
	t.Run("the commit turns status on, main does not", func(t *testing.T) {
		r := newPublishRig(t, statusOff)
		r.commitConfig(statusOn)
		c := r.noted(nil)
		wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}}), r.poster, "does not enable status")
	})
}

// Owner decision on §2.6: the tip, not the merge base. status: changed on
// main after the branch point, both ways: main's tip decides.
func TestPublishStatus_MainsTipDecidesNotTheBranchPoint(t *testing.T) {
	t.Run("turned on after the branch point", func(t *testing.T) {
		r := newPublishRig(t, statusOff)
		c := r.noted(nil)
		tip := r.advanceMain(statusOnNamed)
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		wantPublishPosted(t, res, r.poster, c, "ci / Test")
		if res.Base != tip {
			t.Fatalf("status read from %s, want main's tip %s", res.Base, tip)
		}
	})
	t.Run("turned off after the branch point", func(t *testing.T) {
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		r.advanceMain(statusOff)
		wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}}), r.poster, "does not enable status")
	})
}

// A tip that cannot be fetched is a refusal: never the local
// refs/remotes/origin/*, never the commit's own base.
func TestPublishStatus_NoTipNoStatus(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	gitIn(t, r.dir, "fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main")
	gitIn(t, r.dir, "remote", "set-head", "origin", "main")
	gitIn(t, r.bare, "symbolic-ref", "HEAD", "refs/heads/gone")
	wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}}), r.poster, "default branch")
}

// --trusted-anchor pins the commit status: is read from, in place of the tip.
func TestPublishStatus_TrustedAnchorPinsTheBase(t *testing.T) {
	r := newPublishRig(t, statusOnNamed)
	c := r.noted(nil)
	r.advanceMain(statusOff)
	res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}, TrustedAnchor: r.base})
	wantPublishPosted(t, res, r.poster, c, "ci / Test")
	if res.Base != r.base || res.BaseSource != "caller" {
		t.Fatalf("base %s from %q, want the pinned %s from the caller", res.Base, res.BaseSource, r.base)
	}
	if _, err := r.svc.PublishStatus(context.Background(), StatusPublishOptions{Commit: c, Keys: []string{r.key()}, TrustedAnchor: "main"}, r.poster); err == nil {
		t.Fatal("a trusted anchor that is not a full object id must be an error")
	}
}

// §2.2: a remote URL that names no forge repository is refused.
func TestPublishStatus_RefusesARemoteItCannotMap(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	gitIn(t, r.dir, "remote", "add", "plain", r.bare)
	wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Remote: "plain", Keys: []string{r.key()}}), r.poster, "forge repository")
}

// §2.5: a retired key's note is accepted only when pinned, within its bound.
func TestPublishStatus_ARetiredKeyOnlyWhenPinned(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	old := r.key()
	_, _, newFP := otherKey(t)
	pinned := r.svc.WithPinnedRetiredKeys([]domain.RetiredKey{{Key: old, LastSigned: c}})
	wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{newFP}}), r.poster, "not trusted")
	wantPublishPosted(t, r.runWith(pinned, StatusPublishOptions{Commit: c, Keys: []string{newFP}}), r.poster, c, domain.DefaultStatusContext)
}

// The forge refusing the post is its own outcome, with its words kept for a
// person.
func TestPublishStatus_TheForgeRefuses(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	r.poster.failOn = map[string]error{"success": fmt.Errorf("%w (HTTP 422): No commit found for SHA", domain.ErrForgeRejected)}
	res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
	if res.Outcome != StatusPublishForgeRefused || !strings.Contains(res.Detail, "No commit found") {
		t.Fatalf("result %+v, want forge-refused with the forge's words", res)
	}
}

// #523 review: an error that is not a definite 4xx answer (a 5xx, a lost
// connection) leaves open whether the success landed: unknown, confirmed
// like any other post, error posted only if the note changed.
func TestPublishStatus_APostErrorThatIsNotARefusal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		outcome StatusPublishOutcome
		states  []string
	}{
		{"the note unchanged", false, StatusPublishPostUnknown, nil},
		{"the note replaced", true, StatusPublishNoteChanged, []string{"error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPublishRig(t, statusOn)
			c := r.noted(nil)
			cut := &cuttingPoster{fakePoster: r.poster, err: errors.New("gh: Bad Gateway (HTTP 502)"), cut: func() {
				if tc.replace {
					gitIn(r.t, r.dir, "notes", "--ref=warden", "remove", c)
					r.writeNote(c, signAs(r.t, r.svc, attestRecord(c, "replaced")))
					r.publish()
				}
			}}
			res, err := r.svc.PublishStatus(context.Background(), StatusPublishOptions{Commit: c, Keys: []string{r.key()}}, cut)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tc.outcome || !strings.Contains(res.Detail, "502") {
				t.Fatalf("outcome %s detail %q, want %s naming the forge's answer", res.Outcome, res.Detail, tc.outcome)
			}
			var states []string
			for _, p := range r.poster.posts {
				states = append(states, p.state)
			}
			if strings.Join(states, ",") != strings.Join(tc.states, ",") {
				t.Fatalf("posts %v, want %v", states, tc.states)
			}
		})
	}
}

// #523 review: a merge ref that appears on the remote between the check and
// the re-read makes the commit a named-commit run after all: treated like a
// changed note, error posted over the success.
func TestPublishStatus_AMergeRefAppearsWhileItPosts(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	r.poster.onPost = func(p post) {
		if p.state == "success" {
			gitIn(r.t, r.dir, "push", "-q", "--no-verify", "origin", c+":refs/warden/merge/"+c)
		}
	}
	res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
	if res.Outcome != StatusPublishNoteChanged || !strings.Contains(res.NoteNow, "merge") {
		t.Fatalf("result %+v, want note-changed naming the merge ref", res)
	}
	if len(r.poster.posts) != 2 || r.poster.posts[1].state != "error" {
		t.Fatalf("posts %+v, want success then error", r.poster.posts)
	}
}

// #523 review: git applies url.<base>.insteadOf to the address it is handed,
// so the address get-url returned can be rewritten a second time: the note
// and status: would come from one repository and the success go to another.
// Refused.
func TestPublishStatus_RefusesAnAddressGitRewritesAgain(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	// Two chained rules: get-url applies the first (gh: → the forge
	// address), and git, handed that address, applies the second.
	gh := userAt("git", "github.com")
	gitIn(t, r.dir, "remote", "set-url", "origin", "gh:acme/widget.git")
	gitIn(t, r.dir, "config", "url."+gh+":.insteadOf", "gh:")
	gitIn(t, r.dir, "config", "url."+gh+":acme/other.insteadOf", gh+":acme/widget")
	wantPublishRefused(t, r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}}), r.poster, "rewrites")
}

// userAt is user@host, assembled so no literal reads as an e-mail address.
func userAt(user, host string) string { return user + "@" + host }

// §2.3: a note replaced between the check and the re-read gets error posted
// over the success; if that post fails too, the success stays and the result
// says it is stale. Never a second success.
func TestPublishStatus_TheNoteChangesWhileItPosts(t *testing.T) {
	replace := func(r *publishRig, c string) func(post) {
		return func(p post) {
			if p.state != "success" {
				return
			}
			gitIn(r.t, r.dir, "notes", "--ref=warden", "remove", c)
			r.writeNote(c, signAs(r.t, r.svc, attestRecord(c, "replaced")))
			r.publish()
		}
	}
	t.Run("error posted", func(t *testing.T) {
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		r.poster.onPost = replace(r, c)
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		if res.Outcome != StatusPublishNoteChanged {
			t.Fatalf("outcome %s, want note-changed", res.Outcome)
		}
		if len(r.poster.posts) != 2 || r.poster.posts[1].state != "error" || r.poster.posts[1].context != domain.DefaultStatusContext ||
			r.poster.posts[1].description != "the warden note changed while the status was posted" {
			t.Fatalf("posts %+v, want success then error under the same context", r.poster.posts)
		}
	})
	t.Run("the error post fails too", func(t *testing.T) {
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		r.poster.onPost = replace(r, c)
		r.poster.failOn = map[string]error{"error": errors.New("HTTP 401: Bad credentials")}
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		if res.Outcome != StatusPublishStale || res.NoteNow == "" {
			t.Fatalf("result %+v, want the stale outcome naming the note's new state", res)
		}
		if len(r.poster.posts) != 1 {
			t.Fatalf("posts %+v: never a second success", r.poster.posts)
		}
	})
	t.Run("the re-read fails", func(t *testing.T) {
		// Owner decision: a note that cannot be read again is not known to be
		// unchanged, so it counts as changed.
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		r.poster.onPost = func(p post) {
			if p.state == "success" {
				t.Setenv("FAKE_FORGE_ROOT", t.TempDir()) // the forge's git is gone
			}
		}
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		if res.Outcome != StatusPublishNoteChanged || !strings.Contains(res.NoteNow, "could not be read again") {
			t.Fatalf("result %+v, want note-changed: could not be read again", res)
		}
		if len(r.poster.posts) != 2 || r.poster.posts[1].state != "error" {
			t.Fatalf("posts %+v, want success then error", r.poster.posts)
		}
	})
	t.Run("removed", func(t *testing.T) {
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		r.poster.onPost = func(p post) {
			if p.state != "success" {
				return
			}
			gitIn(r.t, r.dir, "notes", "--ref=warden", "remove", c)
			r.publish()
		}
		res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
		if res.Outcome != StatusPublishNoteChanged || !strings.Contains(res.NoteNow, "gone") {
			t.Fatalf("result %+v, want note-changed, the note gone", res)
		}
	})
}

// #523 review: a remote URL's userinfo (a token) never reaches the result,
// whichever network call fails: the first ls-remote, a fetch, or the
// re-read after posting.
func TestPublishStatus_NeverRepeatsTheRemotesToken(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failFrom string
		outcome  StatusPublishOutcome
	}{
		{"ls-remote", "1", StatusPublishRefused},
		{"the fetch", "2", StatusPublishRefused},
		{"the re-read", "4", StatusPublishNoteChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPublishRig(t, statusOn)
			c := r.noted(nil)
			gitIn(t, r.dir, "remote", "set-url", "origin", credURL("ssh", "git:FAKETOKEN", "github.com/acme/widget.git"))
			t.Setenv("FAKE_SSH_FAIL_FROM", tc.failFrom)
			res := r.run(StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
			if res.Outcome != tc.outcome {
				t.Fatalf("outcome %s, want %s: %+v", res.Outcome, tc.outcome, res)
			}
			if all := fmt.Sprintf("%+v", res); strings.Contains(all, "FAKETOKEN") || !strings.Contains(all, "refused") {
				t.Fatalf("the result must say the remote refused, without the token: %s", all)
			}
		})
	}
}

// A remote that hangs before the post ends in a refusal at the time limit,
// not a hung job.
func TestPublishStatus_AHangingRemoteIsRefusedInTime(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	t.Setenv("FAKE_SSH_SLEEP", "60")
	svc := r.svc.withStatusLimits(statusLimits{net: time.Second, post: time.Second, confirm: time.Second})
	start := time.Now()
	res := r.runWith(svc, StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
	wantPublishRefused(t, res, r.poster, "cannot be read")
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("took %s with a 1s limit", took)
	}
}

// #523 review: once success may have been posted, an interruption must not
// leave it unconfirmed. The re-read and the error post run detached from the
// cancelled context, under their own time limit.
func TestPublishStatus_AnInterruptionAfterThePostStillConfirms(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		outcome StatusPublishOutcome
		states  []string
	}{
		{"the note unchanged", false, StatusPublishPosted, []string{"success"}},
		{"the note replaced", true, StatusPublishNoteChanged, []string{"success", "error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPublishRig(t, statusOn)
			c := r.noted(nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.poster.onPost = func(p post) {
				if p.state != "success" {
					return
				}
				cancel() // SIGINT right after the forge took the post
				if tc.replace {
					gitIn(r.t, r.dir, "notes", "--ref=warden", "remove", c)
					r.writeNote(c, signAs(r.t, r.svc, attestRecord(c, "replaced")))
					r.publish()
				}
			}
			res := r.runCtx(ctx, r.svc, StatusPublishOptions{Commit: c, Keys: []string{r.key()}})
			if res.Outcome != tc.outcome || len(r.poster.posts) != len(tc.states) {
				t.Fatalf("outcome %s posts %+v, want %s %v", res.Outcome, r.poster.posts, tc.outcome, tc.states)
			}
			for i, st := range tc.states {
				if r.poster.posts[i].state != st {
					t.Fatalf("posts %+v, want %v", r.poster.posts, tc.states)
				}
			}
		})
	}
}

// #523 review: a post cut off by cancellation or its time limit may have
// reached the forge. Its outcome is unknown, not refused: the note is read
// again, and error is posted only if the note changed.
func TestPublishStatus_APostWithAnUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		outcome StatusPublishOutcome
		states  []string
	}{
		{"the note unchanged", false, StatusPublishPostUnknown, nil},
		{"the note replaced", true, StatusPublishNoteChanged, []string{"error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPublishRig(t, statusOn)
			c := r.noted(nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cut := &cuttingPoster{fakePoster: r.poster, cut: func() {
				cancel() // SIGINT while gh is posting
				if tc.replace {
					gitIn(r.t, r.dir, "notes", "--ref=warden", "remove", c)
					r.writeNote(c, signAs(r.t, r.svc, attestRecord(c, "replaced")))
					r.publish()
				}
			}}
			res, err := r.svc.PublishStatus(ctx, StatusPublishOptions{Commit: c, Keys: []string{r.key()}}, cut)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tc.outcome {
				t.Fatalf("outcome %s, want %s: %+v", res.Outcome, tc.outcome, res)
			}
			if res.Outcome == StatusPublishForgeRefused {
				t.Fatal("a cut-off post is not a refusal")
			}
			var states []string
			for _, p := range r.poster.posts {
				states = append(states, p.state)
			}
			if strings.Join(states, ",") != strings.Join(tc.states, ",") {
				t.Fatalf("posts %v, want %v", states, tc.states)
			}
			if left := gitIn(t, r.dir, "for-each-ref", "refs/warden/private/"); left != "" {
				t.Fatalf("private refs left behind:\n%s", left)
			}
		})
	}
}

// cuttingPoster cuts its first success post off mid-call: cut runs, and the
// post returns the cancelled context's error, as a killed gh would, with
// nothing recorded (whether it landed is unknown).
type cuttingPoster struct {
	*fakePoster
	cut func()
	// err, when set, is what the cut-off post returns; otherwise the
	// context's error, as a killed gh would.
	err  error
	done bool
}

func (c *cuttingPoster) PublishStatusTo(ctx context.Context, repo domain.ForgeRepo, sha, state, statusContext, description string) error {
	if state == "success" && !c.done {
		c.done = true
		c.cut()
		if c.err != nil {
			return c.err
		}
		return ctx.Err()
	}
	return c.fakePoster.PublishStatusTo(ctx, repo, sha, state, statusContext, description)
}

// credURL assembles a URL with userinfo at run time: a fixture, written so
// no literal URL with a password sits in the source for a scanner to flag.
func credURL(scheme, userinfo, rest string) string {
	return scheme + "://" + userinfo + "@" + rest
}

// #523 review: a URL given as --remote, with user:token or a bare token, is
// never repeated: not as the argument, not in git's words, not in the error.
func TestPublishStatus_NeverRepeatsATokenGivenAsTheRemote(t *testing.T) {
	for _, remote := range []string{
		credURL("https", "u:FAKETOKEN", "github.invalid/acme/widget.git"),
		credURL("https", "FAKETOKEN", "github.invalid/acme/widget.git"),
	} {
		r := newPublishRig(t, statusOn)
		c := r.noted(nil)
		res, err := r.svc.PublishStatus(context.Background(), StatusPublishOptions{Commit: c, Remote: remote, Keys: []string{r.key()}}, r.poster)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != StatusPublishRefused || len(r.poster.posts) != 0 {
			t.Fatalf("outcome %s posts %+v, want a refusal", res.Outcome, r.poster.posts)
		}
		if all := fmt.Sprintf("%+v", res); strings.Contains(all, "FAKETOKEN") {
			t.Fatalf("the result repeats the token: %s", all)
		}
	}
}

// #523 review: a private ref that could not be deleted does not fail the
// publish; a notice names it.
func TestPublishStatus_APrivateRefThatStaysIsNamed(t *testing.T) {
	r := newPublishRig(t, statusOn)
	c := r.noted(nil)
	private := filepath.Join(r.dir, ".git", "refs", "warden", "private")
	r.poster.onPost = func(p post) {
		if p.state != "success" {
			return
		}
		entries, err := os.ReadDir(private)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, e := range entries { // lock every private ref this run holds
			if err := os.WriteFile(filepath.Join(private, e.Name()+".lock"), nil, 0o600); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	res, err := r.svc.PublishStatus(context.Background(), StatusPublishOptions{Commit: c, Keys: []string{r.key()}}, r.poster)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != StatusPublishPosted {
		t.Fatalf("outcome %s, want posted: a ref that stayed is no failure", res.Outcome)
	}
	notices := strings.Join(res.Notices, "\n")
	if !strings.Contains(notices, "refs/warden/private/") || !strings.Contains(notices, "stayed") {
		t.Fatalf("notices %q must name the private ref that stayed", res.Notices)
	}
}
