package git

import (
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// #533 review: a gate pass binds a digest of the URLs git really pushes to.
// That is pushurl over url, with insteadOf and pushInsteadOf applied, and a
// new URL after set-url is another destination. Only the digest leaves the
// function, because a URL can hold credentials.
func TestPushURLDigest_IsWhereGitPushes(t *testing.T) {
	dir := newTestRepo(t)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(urls ...string) string { return domain.DigestBytes([]byte(strings.Join(urls, "\n"))) }
	read := func() string {
		t.Helper()
		got, err := r.PushURLDigest("origin")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	gitRun(t, dir, "remote", "add", "origin", "https://example.invalid/a.git")
	if got := read(); got != digest("https://example.invalid/a.git") {
		t.Fatalf("plain url: %s", got)
	}
	gitRun(t, dir, "config", "remote.origin.pushurl", "https://example.invalid/push.git")
	if got := read(); got != digest("https://example.invalid/push.git") {
		t.Fatalf("pushurl must win over url: %s", got)
	}
	gitRun(t, dir, "config", "--add", "remote.origin.pushurl", "https://example.invalid/mirror.git")
	if got := read(); got != digest("https://example.invalid/push.git", "https://example.invalid/mirror.git") {
		t.Fatalf("every push URL must count: %s", got)
	}
	gitRun(t, dir, "config", "--unset-all", "remote.origin.pushurl")
	gitRun(t, dir, "config", "url.https://example.invalid/rewritten/.pushInsteadOf", "https://example.invalid/")
	if got := read(); got != digest("https://example.invalid/rewritten/a.git") {
		t.Fatalf("pushInsteadOf must be applied: %s", got)
	}
	before := read()
	gitRun(t, dir, "remote", "set-url", "origin", "https://example.invalid/b.git")
	if read() == before {
		t.Fatal("another URL after set-url must be another destination")
	}
	if strings.Contains(read(), "example.invalid") {
		t.Fatal("only a digest may leave the function")
	}
	if _, err := r.PushURLDigest("nosuchremote"); err == nil {
		t.Fatal("an unknown remote must be an error, and no reuse")
	}
}
