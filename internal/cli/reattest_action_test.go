package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// The warden-reattest action warns when a repository pins no trusted_keys by
// grepping `warden status` for the provenance line. #554 changed that line,
// so the action's pattern is tied here to provenanceMode in all four cases
// (a signing key or none, a roster or none): it must match exactly when a
// roster is enforced. "enforcing a roster" is in the old and the new text,
// so the action also works with an older warden.
func TestReattestActionDetectsARosterFromStatus(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "actions", "warden-reattest", "action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`warden status 2>/dev/null \| grep -q '([^']+)'`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("action.yml no longer greps `warden status` for the provenance line; update this test with it")
	}
	pattern := regexp.MustCompile(string(m[1]))

	for name, tc := range map[string]struct {
		roster []string
		pub    string
		fp     string
	}{
		"key, no roster":    {nil, "AAAA", "abc"},
		"no key, no roster": {nil, "", ""},
		"key, roster":       {[]string{"abc"}, "AAAA", "abc"},
		"no key, roster":    {[]string{"abc"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			out := "provenance: " + provenanceMode(provenanceStub{cfg: domain.Config{TrustedKeys: tc.roster}, pub: tc.pub, fp: tc.fp})
			matched := false
			for _, line := range strings.Split(out, "\n") {
				matched = matched || pattern.MatchString(line)
			}
			if want := len(tc.roster) > 0; matched != want {
				t.Errorf("pattern %q matched=%v, want %v (roster enforced: %v):\n%s", pattern, matched, want, want, out)
			}
		})
	}
}
