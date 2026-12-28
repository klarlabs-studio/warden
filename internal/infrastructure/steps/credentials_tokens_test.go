package steps

import (
	"strings"
	"testing"
)

// tokenExamples holds made-up tokens for every pattern that is no key header,
// put together from pieces so that no file of the repository holds one.
func tokenExamples() map[string][]string {
	long := strings.Repeat("Zq7x", 9)
	mixed := "Zq7_x-" + long[:34] // 40 characters, as few as count with a "-" or "_"
	return map[string][]string{
		"github-token":      {"gh" + "p_" + long, "gh" + "s_" + long},
		"github-pat":        {"github" + "_pat_" + long + long},
		"aws-access-key-id": {"AK" + "IA" + strings.Repeat("Q7", 8), "AS" + "IA" + strings.Repeat("Q7", 8)},
		"slack-token":       {"xo" + "xb-" + long},
		"anthropic-api-key": {"sk-" + "ant-" + long},
		"openai-api-key": {"sk-" + long, "sk-" + "proj-" + long, "sk-" + "proj-" + mixed, "sk-" + "svcacct-" + mixed, "sk-" + "svcacct-" + long + long,
			"sk-" + "admin-" + mixed},
		"google-api-key":    {"AI" + "za" + long[:35], "AI" + "za" + long[:34] + "-"},
		"stripe-secret-key": {"sk" + "_live_" + long, "rk" + "_live_" + long},
		"npm-token":         {"npm" + "_" + long},
		"age-secret-key":    {"AGE-SECRET-" + "KEY-1" + strings.Repeat("Q7", 29), "AGE-SECRET-" + "KEY-PQ-1" + strings.Repeat("Q7", 29)},
	}
}

// tokenBreaks are the signs that can stand right before a token, as they are
// and written out.
var tokenBreaks = []string{
	"", "\n", "\r", "\t", " ", `"`, "=", ":", "/",
	`\n`, `\\n`, `\r\n`, `\t`, `\f`, `\v`, `\0`, `\012`, `\x0a`, `\x0A`, `\u000a`, `\u000A`, `\u2028`, `\U0000000a`, `\u{a}`,
	"%0A", "%0a", "%0D%0A", "%250A", "%20", "%3D", "%22", "&#10;", "&#xA;", "=0A", "=3D", "\x1b[0m", `\e[1;32m`, `\033[0m`,
}

// tokenAround are the forms in which a file defers to a variable or a command,
// and "%" in them is where a token can stand all the same.
var tokenAround = []string{
	"%", "KEY=${KEY:-%}", "KEY=${KEY:=a %}", "KEY=$(echo %)", "KEY=`echo %`", `KEY={{ "%" }}`, `KEY: ${{ env.KEY || '%' }}`,
	"KEY=<%>", `{"a": "%", "c": "d"}`,
}

// Every token, behind every break, in every form around it.
func TestCredentialsTokens_BehindAnyBreakAndInsideAnyForm(t *testing.T) {
	examples := tokenExamples()
	for i := range credentialPatterns {
		p := &credentialPatterns[i]
		if p.follows != nil {
			continue // TestKeys_EveryKindInEveryForm
		}
		if len(examples[p.id]) == 0 {
			t.Errorf("%s: no example here", p.id)
		}
		for _, value := range examples[p.id] {
			for _, before := range tokenBreaks {
				for _, around := range tokenAround {
					content := strings.Replace(around, "%", "a"+before+value, 1)
					if before == "" {
						content = strings.Replace(around, "%", value, 1)
					}
					found := secretsIn([]byte(content + "\n"))
					if len(found) != 1 || found[0].pattern.id != p.id || found[0].text != value {
						t.Errorf("%s behind %q in %s: %d findings", p.id, before, around, len(found))
					}
				}
			}
		}
	}
}

// Several in one line are all found: one left out could be the new one.
func TestCredentialsTokens_SeveralInOneLine(t *testing.T) {
	for id, values := range tokenExamples() {
		for _, before := range []string{" ", `\n`, "%0A"} {
			if found := secretsIn([]byte(strings.Repeat(before+values[len(values)-1], 3))); len(found) != 3 {
				t.Errorf("%s behind %q: %d findings, want 3", id, before, len(found))
			}
		}
	}
}

// What only defers to a variable is the right state of a file, and a token's
// first letters inside a word begin none.
func TestCredentialsTokens_NoneHere(t *testing.T) {
	word := strings.Repeat("abcd", 9)
	for _, content := range []string{
		"//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}",
		"TOKEN=${GITHUB_TOKEN:-}", "TOKEN=${npm_config_registry_auth_token_of_the_build}",
		"TOKEN: ${{ secrets.GITHUB_TOKEN }}", "TOKEN: {{ .Values.github_pat_name }}", "TOKEN=$(gh auth token)", "TOKEN=<ghp_your_token>",
		"KEY=sk-proj-your-key-here", "KEY=sk-svcacct-your_service_account_key", "KEY=<sk-admin-your-admin-key-goes-here>",
		"task-" + word, "task-proj-" + word + "-" + word, "a/desk-" + word, `C:\new\risk-` + word, `\task-` + word, "%0Atask-" + word, "disk-proj-" + word,
		"my" + tokenExamples()["npm-token"][0], "X" + tokenExamples()["aws-access-key-id"][0],
	} {
		if found := secretsIn([]byte(content + "\n")); len(found) != 0 {
			t.Errorf("%s: reported as %s", content, found[0].pattern.id)
		}
	}
}
