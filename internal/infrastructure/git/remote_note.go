package git

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"go.klarlabs.de/warden/internal/domain"
)

// PrivateRefPrefix is where a read of the remote's objects keeps them while
// it reads (ADR 0015 §2.2): never refs/notes/warden, which may hold an
// unpublished local note, and never a ref another warden reads. Each fetch
// gets its own ref below it, and releases it.
const PrivateRefPrefix = "refs/warden/private/"

// RemoteFetchURL is the URL git fetches remote from, as git itself resolves
// it (url.<base>.insteadOf applied): the repository warden would actually
// read. A remote that does not exist is an error.
//
// Its error never repeats remote's userinfo: a caller can pass a URL where
// a remote name belongs, and a URL can carry a token.
func (r *Repo) RemoteFetchURL(remote string) (string, error) {
	if err := refuseOption(remote); err != nil {
		return "", redactErr(err, remote)
	}
	out, err := r.run("remote", "get-url", "--", remote)
	if err != nil {
		return "", redactErr(fmt.Errorf("git: remote %q: %w", remote, err), remote)
	}
	return out, nil
}

// ResolvesToItself reports whether git reads url as url: git applies
// url.<base>.insteadOf to every address it is handed, so an address that
// get-url already rewrote can be rewritten a second time (#523 review). A
// caller that maps url to a forge repository and then hands it back to git
// must know git will talk to that same repository.
func (r *Repo) ResolvesToItself(url string) (bool, error) {
	if err := refuseOption(url); err != nil {
		return false, redactErr(err, url)
	}
	out, err := r.run("ls-remote", "--get-url", url)
	if err != nil {
		return false, redactErr(err, url)
	}
	return out == url, nil
}

// LsRemote asks the repository at url for the current value of each ref in
// refs, exactly as named ("HEAD", "refs/notes/warden"). A ref the remote does
// not have is absent from the map. It writes nothing.
func (r *Repo) LsRemote(ctx context.Context, url string, refs ...string) (map[string]string, error) {
	if err := refuseOption(url); err != nil {
		return nil, redactErr(err, url)
	}
	args := append([]string{"ls-remote", "--", url}, refs...)
	out, err := r.runCtx(ctx, args...)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, ref := range refs {
		want[ref] = true
	}
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		oid, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || !want[name] || !IsObjectID(oid) {
			continue // ls-remote matches patterns by suffix; keep only exact names
		}
		got[name] = oid
	}
	return got, nil
}

// FetchPrivate fetches the object oid (a full object id) from url into a ref
// of its own under PrivateRefPrefix, unique to this call, so two runs never
// share one. release deletes that ref; call it on every path out, failure
// and cancellation included. It is safe to call more than once; it returns
// an error naming the ref when the delete failed and the ref stayed. On
// error no ref is left behind. Nothing is written to the remote.
func (r *Repo) FetchPrivate(ctx context.Context, url, oid string) (ref string, release func() error, err error) {
	if !IsObjectID(oid) {
		return "", nil, fmt.Errorf("git: fetch %q: not a full object id", oid)
	}
	if err := refuseOption(url); err != nil {
		return "", nil, redactErr(err, url)
	}
	ref, err = privateRefName()
	if err != nil {
		return "", nil, err
	}
	var once sync.Once
	var releaseErr error
	release = func() error {
		once.Do(func() {
			// The ref itself, never what it points at: were it turned into a
			// symbolic ref, a plain -d would delete its target (a branch).
			if _, err := r.run("update-ref", "--no-deref", "-d", ref); err != nil {
				releaseErr = fmt.Errorf("git: the private ref %s stayed: %w", ref, err)
			}
		})
		return releaseErr
	}
	_, err = r.runCtx(ctx, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--", url, "+"+oid+":"+ref)
	if err != nil {
		_ = release()
		return "", nil, err
	}
	if got, err := r.runObjects("rev-parse", "--verify", "--quiet", ref); err != nil || got != oid {
		_ = release()
		return "", nil, fmt.Errorf("git: fetched %s, but %s holds %q", oid, ref, got)
	}
	return ref, release, nil
}

// ReadNoteAt reads sha's note from the notes commit notes (a full id),
// hash-verified as ReadNoteOf reads refs/notes/warden, and names the note
// blob it read. A commit with no note there is (nil, "", nil).
func (r *Repo) ReadNoteAt(notes, sha string) (obj *NoteObject, blob string, err error) {
	if !IsObjectID(notes) {
		return nil, "", fmt.Errorf("git: notes commit %q is not a full object id", notes)
	}
	content, blob, format, found, err := r.noteContentIn(notes, sha)
	if err != nil || !found {
		return nil, "", err
	}
	var rec domain.RunRecord
	if err := json.Unmarshal(content, &rec); err != nil {
		return nil, "", fmt.Errorf("git: unmarshal run record for %s: %w", sha, err)
	}
	return &NoteObject{Record: &rec, HashedID: blobID(format, content)}, blob, nil
}

// privateRefName is a ref name no other run will choose: pid and 128 random
// bits.
func privateRefName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("git: private ref name: %w", err)
	}
	return fmt.Sprintf("%s%d-%s", PrivateRefPrefix, os.Getpid(), hex.EncodeToString(b[:])), nil
}

// runCtx is run, stopped when ctx is done. Its error never carries the
// userinfo of a URL among args: git's error names its arguments, and git's
// or ssh's stderr can name the URL, and an https remote can carry a token in
// it (#523 review).
func (r *Repo) runCtx(ctx context.Context, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmd := gitCmd(r.Dir, args...)
	c := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	c.Dir, c.Env = cmd.Dir, cmd.Env
	// A killed git can leave a child (ssh, a credential helper) holding its
	// pipes; stop waiting for them soon after.
	c.WaitDelay = 5 * time.Second
	out, err := runCmd(c, args)
	if err != nil {
		err = redactErr(err, args...)
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = errors.Join(ctxErr, err)
		}
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// schemeUserinfo matches the userinfo of any scheme://userinfo@ in a text.
var schemeUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@'"]+@`)

// redactErr is err with the userinfo of every URL in args removed from its
// text, wherever it appears (git's own argument list, or ssh naming the
// host as user:password@host), and any other scheme://userinfo@ masked.
// The error chain is not kept: an unwrapped cause would still carry it.
func redactErr(err error, args ...string) error {
	if err == nil {
		return nil
	}
	return errors.New(Redact(err.Error(), args...))
}

// Redact removes from s the userinfo of every URL in urls, and masks any
// other scheme://userinfo@ it finds.
func Redact(s string, urls ...string) string {
	for _, u := range urls {
		scheme, rest, ok := strings.Cut(u, "://")
		if !ok {
			continue // scp-like user@host:path carries a user name, never a secret
		}
		host, _, _ := strings.Cut(rest, "/")
		at := strings.LastIndex(host, "@")
		if at <= 0 {
			continue
		}
		userinfo := host[:at]
		_, pass, hasPass := strings.Cut(userinfo, ":")
		// A bare user is a secret only over http(s), where a token can sit
		// there; ssh://git@host names a user, and masking "git" everywhere
		// would only garble the message.
		web := strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http")
		if !hasPass && !web {
			continue
		}
		// As written, and percent-decoded: git and ssh can name the user
		// info decoded (a password with %40 as "@").
		secrets := []string{userinfo}
		if hasPass && pass != "" {
			secrets = append(secrets, pass)
		}
		for _, sec := range append([]string(nil), secrets...) {
			if dec, err := neturl.PathUnescape(sec); err == nil && dec != sec {
				secrets = append(secrets, dec)
			}
		}
		// Longest first, so a password inside the whole user info does not
		// leave the rest of it behind.
		sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
		for _, sec := range secrets {
			s = strings.ReplaceAll(s, sec, "<redacted>")
		}
	}
	return schemeUserinfo.ReplaceAllString(s, "${1}<redacted>@")
}

// PushURLDigest is a digest of every URL git will push to for remote, as
// git resolves them: remote.<name>.pushurl over url, with url.*.insteadOf and
// pushInsteadOf applied (`git remote get-url --push --all`). Only the digest
// leaves this function, because a URL can carry credentials. A gate pass
// binds it (ADR 0016), so a pass for one destination never counts for
// another after `git remote set-url`, or in another clone. An unreadable
// remote is an error, and no reuse.
func (r *Repo) PushURLDigest(remote string) (string, error) {
	if err := refuseOption(remote); err != nil {
		return "", redactErr(err, remote)
	}
	out, err := r.run("remote", "get-url", "--push", "--all", "--", remote)
	if err != nil {
		return "", redactErr(fmt.Errorf("git: remote %q: %w", remote, err), remote)
	}
	urls := strings.Fields(out)
	if len(urls) == 0 {
		return "", fmt.Errorf("git: remote %q has no push URL", remote)
	}
	return domain.DigestBytes([]byte(strings.Join(urls, "\n"))), nil
}
