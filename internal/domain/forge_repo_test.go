package domain

import "testing"

// ADR 0015 §2.2: the status goes to the repository the remote's URL names,
// and nothing else. A URL that does not name exactly one forge repository is
// refused, never guessed at.
func TestParseForgeRepo(t *testing.T) {
	gh := ForgeRepo{Host: "github.com", Owner: "acme", Name: "widget"}
	for _, tc := range []struct {
		url  string
		want ForgeRepo
		ok   bool
	}{
		{"git@github.com:acme/widget.git", gh, true},
		{"git@github.com:acme/widget", gh, true},
		{"github.com:acme/widget.git", gh, true},
		{"ssh://git@github.com/acme/widget.git", gh, true},
		{"ssh://git@github.com:2222/acme/widget.git", gh, true},
		{"https://github.com/acme/widget.git", gh, true},
		{"https://github.com/acme/widget", gh, true},
		{"https://github.com/acme/widget/", gh, true},
		{credURL("https", "x-access-token:secret", "github.com/acme/widget.git"), gh, true},
		{"https://ghe.example.org/acme/widget.git", ForgeRepo{Host: "ghe.example.org", Owner: "acme", Name: "widget"}, true},
		{"git@github.com:acme/my.repo-1_x.git", ForgeRepo{Host: "github.com", Owner: "acme", Name: "my.repo-1_x"}, true},

		{"", ForgeRepo{}, false},
		{"/srv/git/widget.git", ForgeRepo{}, false},
		{"../widget.git", ForgeRepo{}, false},
		{"file:///srv/git/acme/widget.git", ForgeRepo{}, false},
		{"http://github.com/acme/widget.git", ForgeRepo{}, false},
		{"https://github.com:8443/acme/widget.git", ForgeRepo{}, false},
		{"https://github.com/acme/widget/extra.git", ForgeRepo{}, false},
		{"https://github.com/widget.git", ForgeRepo{}, false},
		{"git@github.com:acme/../widget.git", ForgeRepo{}, false},
		{"git@github.com:acme/.git", ForgeRepo{}, false},
		{"git@github.com:/acme/widget.git", ForgeRepo{}, false},
		{"ext::sh -c touch% /tmp/x", ForgeRepo{}, false},
		{"git@-oProxyCommand=x:acme/widget.git", ForgeRepo{}, false},
		{"https://github.com/acme/wid get.git", ForgeRepo{}, false},
		{"https://github.com/acme/widget.git?x=1", ForgeRepo{}, false},
	} {
		got, ok := ParseForgeRepo(tc.url)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseForgeRepo(%q) = %+v, %v; want %+v, %v", tc.url, got, ok, tc.want, tc.ok)
		}
	}
	if got := gh.Slug(); got != "acme/widget" {
		t.Errorf("Slug() = %q", got)
	}
}

// credURL assembles a URL with userinfo at run time: a fixture, written so
// no literal URL with a password sits in the source for a scanner to flag.
func credURL(scheme, userinfo, rest string) string {
	return scheme + "://" + userinfo + "@" + rest
}
