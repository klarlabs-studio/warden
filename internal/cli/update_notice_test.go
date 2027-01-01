package cli

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type releases struct{ asked int }

func (r *releases) RoundTrip(req *http.Request) (*http.Response, error) {
	r.asked++
	body := `{"tag_name":"v9.0.0"}`
	if strings.Contains(req.URL.Path, "security-advisories") {
		body = `[{"vulnerabilities":[{"patched_versions":"8.0.0"}]}]`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// asked runs warden as a released build in a terminal with no CI around it.
func asked(t *testing.T) *releases {
	t.Helper()
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	for _, name := range noCheckWhenSet {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	t.Setenv("WARDEN_UPDATE_CHECK", "")
	r := &releases{}
	version, terminal, transport := Version, atTerminal, releaseTransport
	Version, atTerminal, releaseTransport = "7.0.0", func() bool { return true }, r
	t.Cleanup(func() { Version, atTerminal, releaseTransport = version, terminal, transport })
	return r
}

func TestVersion_SaysANewerReleaseOnStderr(t *testing.T) {
	asked(t)
	code, out, errb := run("version")
	if code != 0 || out != "warden 7.0.0\n" || errb != "warden 9.0.0 is out, you have 7.0.0; a release in between fixes a security problem\n" {
		t.Errorf("%d %q %q", code, out, errb)
	}
	code, out, errb = run("version", "--json")
	if code != 0 || errb != "" || !strings.Contains(out, `"version":"7.0.0"`) ||
		!strings.Contains(out, `"update_check":{"status":"update_available","current":"7.0.0","latest":"9.0.0","security_fix":true}`) {
		t.Errorf("%d %q %q", code, out, errb)
	}
}

func TestVersion_AsksNothing(t *testing.T) {
	setting := func(content string) func(*testing.T) {
		return func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(os.Getenv("WARDEN_CONFIG_DIR"), "config.yaml"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	env := func(name, value string) func(*testing.T) { return func(t *testing.T) { t.Setenv(name, value) } }
	for name, arrange := range map[string]func(*testing.T){
		"the variable":          env("WARDEN_UPDATE_CHECK", "off"),
		"the setting":           setting("update_check: false\n"),
		"an unreadable setting": setting("update_check: [\n"),
		"a misspelled setting":  setting("update_chek: false\n"),
		"CI":                    env("CI", ""),
		"another CI":            env("GITHUB_ACTIONS", "true"),
		"a git hook":            env("GIT_INDEX_FILE", "x"),
		"a gate's step":         env("WARDEN_HOOK", "pre_push"),
		"no terminal":           func(*testing.T) { atTerminal = func() bool { return false } },
		"a development build":   func(*testing.T) { Version = "dev+0123456789ab" },
	} {
		t.Run(name, func(t *testing.T) {
			r := asked(t)
			arrange(t)
			code, _, errb := run("version")
			if code != 0 || errb != "" || r.asked != 0 {
				t.Errorf("%d %q, %d requests", code, errb, r.asked)
			}
			if _, out, _ := run("version", "--json"); !strings.Contains(out, `"update_check":{"status":"not_checked"}`) {
				t.Errorf("json %s", out)
			}
		})
	}
}

// doctor says it too, and asks nothing with --ci.
func TestDoctor_SaysANewerRelease(t *testing.T) {
	r := asked(t)
	laneRepo(t, "steps:\n  pre_push: []\n")
	t.Setenv("WARDEN_CONFIG_DIR", t.TempDir())
	_, _, errb := run("doctor", "--ci")
	if strings.Contains(errb, "is out") || r.asked != 0 {
		t.Errorf("--ci: %q %d", errb, r.asked)
	}
	_, out, errb := run("doctor")
	if !strings.Contains(errb, "warden 9.0.0 is out, you have 7.0.0") || strings.Contains(out, "is out") {
		t.Errorf("%q %q", out, errb)
	}
}
