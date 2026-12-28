package steps

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
)

// history is a repository whose remote has the commit "base" on main.
type history struct {
	t   *testing.T
	dir string
}

func newHistory(t *testing.T) *history {
	t.Helper()
	h := &history{t: t, dir: t.TempDir()}
	remote := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", remote)
	h.git("init", "-q", "-b", "main")
	h.git("remote", "add", "origin", remote)
	h.commit("base", "base.txt", "1\n2\n3\n")
	h.git("push", "-q", "-u", "origin", "main")
	h.git("remote", "set-head", "origin", "main")
	h.git("switch", "-q", "-c", "feat")
	return h
}

func (h *history) try(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t", "-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir = h.dir
	cmd.Env = append(git.ScrubHookEnv(os.Environ()), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_NO_REPLACE_OBJECTS=1")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (h *history) git(args ...string) string {
	h.t.Helper()
	out, err := h.try(args...)
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// commit writes path, or removes it when content is "", and commits.
func (h *history) commit(message, path, content string) string {
	h.t.Helper()
	if content == "" {
		h.git("rm", "-q", path)
	} else {
		writeFileAt(h.t, filepath.Join(h.dir, path), content)
		h.git("add", path)
	}
	h.git("commit", "-q", "-m", message)
	return h.git("rev-parse", "HEAD")
}

// check runs the step as a push of HEAD does.
func (h *history) check() domain.StepResult {
	h.t.Helper()
	paths := strings.Fields(h.git("diff", "--name-only", "origin/main...HEAD"))
	res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{
		Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", PushTarget: "origin", Branch: "feat", Diff: domain.DiffStats{Paths: paths},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

// blames asserts exactly one finding, for this file and line in this commit,
// that says the way out and never the secret.
func (h *history) blames(commit, path string, line int, token string) {
	h.t.Helper()
	res := h.check()
	if res.Status != domain.StepFail || len(res.Findings) != 1 {
		h.t.Fatalf("%s: %d findings, want one: %+v", res.Status, len(res.Findings), res.Findings)
	}
	f := res.Findings[0]
	if f.File != path || f.Line != line || !strings.Contains(f.Message, "commit "+commit[:12]) {
		h.t.Errorf("%s:%d %q, want %s:%d in %s", f.File, f.Line, f.Message, path, line, commit[:12])
	}
	all := res.Summary + f.Message + f.Why
	if value := token[4:]; strings.Contains(all, value[:3]) {
		h.t.Errorf("the secret is printed: %q", all)
	}
	for _, want := range []string{"revoke", "git stash", "git reset --soft " + h.base(), "git commit"} {
		if !strings.Contains(f.Why, want) {
			h.t.Errorf("no %q in %q", want, f.Why)
		}
	}
}

// base is the commit the way out has to name: the newest one on a remote.
func (h *history) base() string {
	if b, err := h.try("merge-base", "HEAD", "@{upstream}"); err == nil {
		return b[:12]
	}
	return h.git("merge-base", "HEAD", "origin/main")[:12]
}

func (h *history) passes() {
	h.t.Helper()
	if res := h.check(); res.Status != domain.StepPass {
		h.t.Errorf("%s: %+v", res.Status, res.Findings)
	}
}

func TestCredentialsPush_AddedAndRemovedAgain(t *testing.T) {
	h := newHistory(t)
	c := h.commit("add", "a.env", "x\nT="+fakeGitHubToken()+"\n")
	h.commit("remove", "a.env", "")
	h.commit("work", "b.txt", "b\n")
	h.blames(c, "a.env", 2, fakeGitHubToken())
}

// Still there at the tip: one finding, for the commit that added it.
func TestCredentialsPush_StillThereIsReportedOnce(t *testing.T) {
	h := newHistory(t)
	c := h.commit("add", "a.env", "T="+fakeAWSKey()+"\n")
	h.commit("more", "a.env", "first\nT="+fakeAWSKey()+"\n")
	h.blames(c, "a.env", 1, fakeAWSKey())
}

func TestCredentialsPush_AMarkedFileCannotHide(t *testing.T) {
	h := newHistory(t)
	h.commit("attributes", ".gitattributes", "*.env -diff\n*.env binary\n")
	c := h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.blames(c, "a.env", 1, fakeNpmToken())
}

func TestCredentialsPush_NamesThatNeedQuoting(t *testing.T) {
	h := newHistory(t)
	name := "ä b\"c.env"
	writeFileAt(t, filepath.Join(h.dir, name), fakeNpmToken()+"\n")
	h.git("add", "-A")
	h.git("commit", "-q", "-m", "add")
	c := h.git("rev-parse", "HEAD")
	h.commit("remove", name, "")
	h.blames(c, name, 1, fakeNpmToken())
}

// What comes from main is on the remote. What somebody wrote while they
// resolved a conflict is new.
func TestCredentialsPush_MergeFromMain(t *testing.T) {
	for name, resolution := range map[string]string{"clean": "1\n2 both\n3\n", "with a secret": "1\n" + fakeGitHubToken() + "\n3\n"} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			h.commit("feat", "base.txt", "1\n2 feat\n3\n")
			h.git("switch", "-q", "main")
			h.commit("main's own, long published", "main.env", fakeAWSKey()+"\n")
			h.commit("main", "base.txt", "1\n2 main\n3\n")
			h.git("push", "-q", "--no-verify", "origin", "main")
			h.git("switch", "-q", "feat")
			if out, err := h.try("merge", "main"); err == nil {
				t.Fatalf("no conflict:\n%s", out)
			}
			c := h.commit("merge", "base.txt", resolution)
			h.commit("later", "base.txt", "1\n2 done\n3\n")
			if name == "clean" {
				h.passes()
			} else {
				h.blames(c, "base.txt", 2, fakeGitHubToken())
			}
		})
	}
}

// Somebody who removes a published secret adds none, also when an earlier
// commit of the branch touched the same file.
func TestCredentialsPush_RemovingAPublishedOnePasses(t *testing.T) {
	h := newHistory(t)
	h.git("switch", "-q", "main")
	h.commit("published", "a.env", "T="+fakeGitHubToken()+"\n")
	h.git("push", "-q", "--no-verify", "origin", "main")
	h.git("switch", "-q", "feat")
	h.git("merge", "-q", "--ff-only", "main")
	h.commit("touch", "a.env", "U=1\nT="+fakeGitHubToken()+"\n")
	h.commit("remove", "a.env", "U=1\n")
	h.passes()
	c := h.commit("a new one", "a.env", "T="+fakeAWSKey()+" "+fakeGitHubToken()+"\n")
	h.commit("remove", "a.env", "U=1\n")
	res := h.check()
	if res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) {
		t.Errorf("%s %+v", res.Status, res.Findings)
	}
}

// Every private key begins with the same line.
func TestCredentialsPush_AnotherPrivateKeyIsNew(t *testing.T) {
	key := func(body string) string {
		return dashes + "BEGIN PRIVATE KEY" + dashes + "\n" + strings.Repeat(body, 40) + "\n" + dashes + "END PRIVATE KEY" + dashes + "\n"
	}
	h := newHistory(t)
	h.git("switch", "-q", "main")
	h.commit("published", "k.pem", key("AbCd"))
	h.git("push", "-q", "--no-verify", "origin", "main")
	h.git("switch", "-q", "feat")
	h.git("merge", "-q", "--ff-only", "main")
	h.commit("same key, one line on", "k.pem", "\n"+key("AbCd"))
	h.commit("gone", "k.pem", "")
	h.passes()
	h.commit("another", "k.pem", key("WxYz"))
	h.commit("gone", "k.pem", "")
	if res := h.check(); res.Status != domain.StepFail {
		t.Error("another key passed")
	}
}

// Commits another remote has are nobody's to rewrite here.
func TestCredentialsPush_FromAnotherRemote(t *testing.T) {
	h := newHistory(t)
	up := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", up)
	h.commit("theirs", "a.env", fakeNpmToken()+"\n")
	h.commit("theirs too", "a.env", "")
	h.git("remote", "add", "upstream", up)
	h.git("push", "-q", "--no-verify", "upstream", "HEAD:main")
	h.commit("mine", "b.txt", "b\n")
	if res := h.check(); res.Status != domain.StepPass || len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "2 commit(s)") {
		t.Errorf("not said: %+v", res)
	}
}

func TestCredentialsPush_FirstPushReadsAll(t *testing.T) {
	h := newHistory(t)
	h.git("remote", "remove", "origin")
	h.git("switch", "-q", "--orphan", "fresh")
	c := h.commit("first", "a.env", fakeNpmToken()+"\n")
	h.commit("second", "a.env", "")
	res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", Branch: "fresh"})
	if err != nil || res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) || !strings.Contains(res.Findings[0].Why, "--orphan") {
		t.Errorf("%v %+v", err, res)
	}
}

// git push sends the real commits, whatever refs/replace shows.
func TestCredentialsPush_ReplacedObjectsAreReadAsTheyAre(t *testing.T) {
	h := newHistory(t)
	clean := h.git("rev-parse", "HEAD")
	c := h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.git("replace", c, clean)
	h.blames(c, "a.env", 1, fakeNpmToken())
}

// The oldest commit of a shallow clone came from the remote; its parents are
// not here, so nothing says what it added.
func TestCredentialsPush_ShallowClone(t *testing.T) {
	h := newHistory(t)
	h.git("switch", "-q", "main")
	h.commit("published", "a.env", fakeNpmToken()+"\n")
	h.commit("tagged", "b.txt", "b\n")
	h.git("tag", "v1")
	h.git("push", "-q", "--no-verify", "origin", "v1")
	dir := filepath.Join(t.TempDir(), "shallow")
	h.git("clone", "-q", "--depth", "1", "--branch", "v1", "file://"+h.git("remote", "get-url", "origin"), dir)
	s := &history{t: t, dir: dir}
	s.git("switch", "-q", "-c", "feat")
	run := func() domain.StepResult {
		res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{Hook: domain.PrePush, WorktreeDir: dir, Remote: "origin", Branch: "feat"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run(); res.Status != domain.StepPass || len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "shallow") {
		t.Errorf("%+v", res)
	}
	c := s.commit("new", "c.env", fakeAWSKey()+"\n")
	s.commit("gone", "c.env", "")
	if res := run(); res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) {
		t.Errorf("%+v", res)
	}
}

// A commit that cannot be read is not a commit without secrets.
func TestCredentialsPush_UnreadableHistoryFails(t *testing.T) {
	h := newHistory(t)
	h.commit("add", "a.txt", "something\n")
	blob := h.git("rev-parse", "HEAD:a.txt")
	h.commit("remove", "a.txt", "")
	if err := os.Remove(filepath.Join(h.dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if res := h.check(); res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, "could not be read") {
		t.Errorf("%+v", res)
	}
}

func TestCredentialsPush_OnlyAtPrePush(t *testing.T) {
	h := newHistory(t)
	h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{Hook: domain.PreCommit, WorktreeDir: h.dir})
	if err != nil || res.Status != domain.StepPass {
		t.Errorf("%v %+v", err, res)
	}
}

func TestCredentialsPush_ManyFindingsAreCut(t *testing.T) {
	h := newHistory(t)
	var b strings.Builder
	for i := range 60 {
		b.WriteString(fakeGitHubToken() + strings.Repeat("7", i+1) + "\n")
	}
	h.commit("add", "a.env", b.String())
	h.commit("remove", "a.env", "")
	res := h.check()
	if n := len(res.Findings); n != maxPushFindings+1 || !strings.Contains(res.Findings[n-1].Message, "40 more") {
		t.Errorf("%d findings, last %+v", n, res.Findings[n-1])
	}
}

// Everything behind a very long line was skipped without a word.
func TestCredentialsStep_ReadsBehindALongLine(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, filepath.Join(dir, "a.js"), strings.Repeat("x", 200<<10)+"\n"+fakeNpmToken()+"\n")
	res := runCredentials(t, dir, "a.js")
	if res.Status != domain.StepFail || res.Findings[0].Line != 2 {
		t.Errorf("%+v", res)
	}
}

func TestCredentialsStep_SaysWhatItDidNotRead(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, filepath.Join(dir, "big.bin"), strings.Repeat("x\n", maxScanBytes))
	if res := runCredentials(t, dir, "big.bin"); res.Status != domain.StepPass || len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "big.bin") {
		t.Errorf("%+v", res)
	}
}

// The cheap look for a pattern's fixed beginning must never change the answer:
// it has to match every example of every kind, in every form.
func TestSecretsIn_TheShortcutMissesNothing(t *testing.T) {
	a := strings.Repeat("Ab1", 30)
	samples := map[string][]string{
		"github-token":      {"ghp_" + a, "gho_" + a, "ghu_" + a, "ghs_" + a, "ghr_" + a},
		"github-pat":        {"github" + "_pat_" + a},
		"aws-access-key-id": {fakeAWSKey(), "AS" + "IA" + strings.Repeat("Q", 16)},
		"slack-token":       {"xox" + "b-" + a, "xox" + "a-" + a, "xox" + "p-" + a, "xox" + "r-" + a, "xox" + "s-" + a},
		"anthropic-api-key": {"sk-" + "ant-" + a},
		"openai-api-key":    {"sk-" + a, "sk-" + "proj-" + a},
		"google-api-key":    {"AI" + "za" + a[:35]},
		"stripe-secret-key": {"sk" + "_live_" + a, "rk" + "_live_" + a},
		"npm-token":         {fakeNpmToken()},
		"age-secret-key":    {"AGE-SECRET-" + "KEY-1" + strings.Repeat("Q7", 29), "AGE-SECRET-" + "KEY-PQ-1" + strings.Repeat("Q7", 29)},
	}
	for _, k := range keyExamples() {
		for _, content := range keyForms(k) {
			samples[k.id] = append(samples[k.id], content)
		}
	}
	for _, p := range credentialPatterns {
		if len(samples[p.id]) == 0 {
			t.Errorf("%s: no example of this kind", p.id)
		}
		for _, s := range samples[p.id] {
			if !p.re.MatchString(s) {
				t.Errorf("%s: %q is no example of it", p.id, s[:8])
			}
			if !slices.ContainsFunc(patternsIn([]byte(s)), func(q *credentialPattern) bool { return q.id == p.id }) {
				t.Errorf("%s: the cheap look skips %q", p.id, s[:8])
			}
			if !slices.ContainsFunc(secretsIn([]byte("one\nx = "+s+"\n")), func(f secret) bool { return f.pattern.id == p.id && f.line >= 2 }) {
				t.Errorf("%s: %q not found", p.id, s[:8])
			}
		}
		delete(samples, p.id)
	}
	for id := range samples {
		t.Errorf("%s: examples without a pattern", id)
	}
}

// The way out names the base of this branch, whatever main is called, whatever
// the branch builds on, and after a merge.
func TestCredentialsPush_TheWayOutNamesTheRealBase(t *testing.T) {
	leak := func(h *history) {
		h.commit("add", "a.env", fakeNpmToken()+"\n")
		h.commit("remove", "a.env", "")
	}
	why := func(h *history, branch string) string {
		res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", Branch: branch})
		if err != nil || len(res.Findings) != 1 {
			h.t.Fatalf("%v %+v", err, res)
		}
		return res.Findings[0].Why
	}
	for name, prepare := range map[string]func(h *history) (base string){
		"another name for main": func(h *history) string {
			h.git("push", "-q", "origin", "main:trunk")
			h.git("remote", "set-head", "origin", "trunk")
			h.git("--git-dir="+h.git("remote", "get-url", "origin"), "symbolic-ref", "HEAD", "refs/heads/trunk")
			h.git("push", "-q", "origin", ":main")
			leak(h)
			return h.git("rev-parse", "origin/trunk")
		},
		"built on another pushed branch": func(h *history) string {
			h.git("switch", "-q", "-c", "below")
			b := h.commit("below", "b.txt", "b\n")
			h.git("push", "-q", "origin", "below")
			h.git("switch", "-q", "feat")
			h.git("merge", "-q", "--ff-only", "below")
			leak(h)
			return b
		},
		"pushed before": func(h *history) string {
			b := h.commit("mine", "b.txt", "b\n")
			h.git("push", "-q", "-u", "origin", "feat")
			leak(h)
			return b
		},
		"after a merge from main": func(h *history) string {
			leak(h)
			h.git("switch", "-q", "main")
			b := h.commit("main", "m.txt", "m\n")
			h.git("push", "-q", "origin", "main")
			h.git("switch", "-q", "feat")
			h.git("merge", "-q", "-m", "merge", "main")
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			base := prepare(h)
			if got := why(h, "feat"); !strings.Contains(got, "git reset --soft "+base[:12]+"` (origin/") || strings.Contains(got, "/HEAD") {
				t.Errorf("want base %s in %q", base[:12], got)
			}
			// And it works: one commit on that base with the same files.
			tree := h.git("rev-parse", "HEAD^{tree}")
			h.git("reset", "-q", "--soft", base)
			h.git("commit", "-q", "--allow-empty", "-m", "one")
			if h.git("rev-parse", "HEAD^{tree}") != tree {
				t.Error("the files changed")
			}
			res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", Branch: "feat"})
			if err != nil || res.Status != domain.StepPass {
				t.Errorf("%v %+v", err, res)
			}
		})
	}
}

// The worktree can hold rebased commits, on a base the user's own branch does
// not have: going back to that one would undo main's new work.
func TestCredentialsPush_TheWayOutFitsTheUsersBranch(t *testing.T) {
	h := newHistory(t)
	old := h.git("rev-parse", "origin/main")
	h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.git("switch", "-q", "main")
	h.commit("main moved on", "m.txt", "m\n")
	h.git("push", "-q", "origin", "main")
	h.git("switch", "-q", "--detach", "feat")
	h.git("rebase", "-q", "origin/main")
	res := h.check()
	if len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Why, "git reset --soft "+old[:12]) {
		t.Errorf("want %s in %+v", old[:12], res.Findings)
	}
}

func TestSecretKind_ShowsNothingOfTheValue(t *testing.T) {
	value := "Zq7Zq7Zq7" + strings.Repeat("A1b2C3", 12)
	for start, want := range map[string]string{
		"ghp" + "_": "GitHub token (ghp_…)", "github" + "_pat_": "GitHub fine-grained token (github_pat_…)", "xox" + "b-": "Slack token (xoxb-…)",
		"sk-" + "ant-": "Anthropic API key (sk-ant-…)", "sk-": "OpenAI API key (sk-…)", "sk-" + "proj-": "OpenAI API key (sk-proj-…)",
		"sk" + "_live_": "Stripe secret key (sk_live_…)",
	} {
		found := secretsIn([]byte(start + value))
		if len(found) == 0 || found[0].kind() != want {
			t.Errorf("%s: %+v, want %q", start, found, want)
		}
	}
	if found := secretsIn([]byte(dashes + "BEGIN EC PRIVATE KEY" + dashes + "\n" + value)); len(found) != 1 || found[0].kind() != "private key" {
		t.Errorf("%+v", found)
	}
}

// One line can hold a certificate and the key behind it.
func TestCredentialsPush_AnotherKeyBehindTheSameCertificate(t *testing.T) {
	block := func(kind, body string) string {
		return dashes + "BEGIN " + kind + dashes + `\n` + strings.Repeat(body, 30) + `\n` + dashes + "END " + kind + dashes + `\n`
	}
	line := func(key string) string {
		return `{"pem":"` + block("CERTIFICATE", "CeRt") + block("PRIVATE KEY", key) + "\"}\n"
	}
	h := newHistory(t)
	h.git("switch", "-q", "main")
	h.commit("published", "k.json", line("AbCd"))
	h.git("push", "-q", "origin", "main")
	h.git("switch", "-q", "feat")
	h.git("merge", "-q", "--ff-only", "main")
	h.commit("the same key", "k.json", " "+line("AbCd"))
	h.commit("gone", "k.json", "{}\n")
	h.passes()
	h.commit("another key", "k.json", line("WxYz"))
	h.commit("gone", "k.json", "{}\n")
	if res := h.check(); res.Status != domain.StepFail {
		t.Error("another key behind the same certificate passed")
	}
	if found := secretsIn([]byte(line("AbCd") + block("PRIVATE KEY", "One1") + block("PRIVATE KEY", "Two2"))); len(found) != 3 || found[1].text == found[2].text {
		t.Errorf("%d keys: %+v", len(found), found)
	}
}

// The branch is pushed, and the gate rebased it: the secret is out, and an
// orphan branch would throw the history away for nothing.
func TestCredentialsPush_RebasedCopiesOfPushedCommits(t *testing.T) {
	h := newHistory(t)
	old := h.git("rev-parse", "origin/main")
	h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.git("push", "-q", "-u", "origin", "feat")
	h.git("switch", "-q", "main")
	h.commit("main moved on", "m.txt", "m\n")
	h.git("push", "-q", "origin", "main")
	h.git("switch", "-q", "--detach", "feat")
	h.git("rebase", "-q", "origin/main")
	res := h.check()
	if len(res.Findings) != 1 {
		t.Fatalf("%+v", res)
	}
	why := res.Findings[0].Why
	if !strings.Contains(why, "the secret is out") || !strings.Contains(why, "git reset --soft "+old[:12]) || strings.Contains(why, "orphan") {
		t.Errorf("%q", why)
	}
}

// What only another branch of another remote has is new to the target: the
// secret of a private backup must not get out with the next push.
func TestCredentialsPush_OnlyOnABackup(t *testing.T) {
	h := newHistory(t)
	backup := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", backup)
	h.git("remote", "add", "backup", backup)
	c := h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.git("push", "-q", "--no-verify", "backup", "feat")
	h.commit("remove", "a.env", "")
	h.blames(c, "a.env", 1, fakeNpmToken())

	// Once origin has it, no push of origin's is stopped for it, and one to
	// another remote is, by name and by URL.
	h.git("push", "-q", "--no-verify", "origin", "feat")
	h.passes()
	public := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", public)
	h.git("remote", "add", "public", public)
	for _, target := range []string{"public", public} {
		res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{
			Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", PushTarget: target, Branch: "feat",
		})
		if err != nil || res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) {
			t.Errorf("%s: %v %+v", target, err, res)
		}
	}
}

// Warden can push to origin itself, and when nobody knows where git pushes, it
// can be any remote: what only one place has is new to the other.
func TestCredentialsPush_EveryPlaceItCanGoTo(t *testing.T) {
	h := newHistory(t)
	base := h.git("rev-parse", "origin/main")
	backup := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", backup)
	h.git("remote", "add", "backup", backup)
	c := h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.git("push", "-q", "--no-verify", "backup", "feat")
	h.commit("more", "b.txt", "b\n")
	run := func(target string, attestOnly bool) domain.StepResult {
		res, err := NewCredentialsStep().Run(context.Background(), application.StepContext{
			Hook: domain.PrePush, WorktreeDir: h.dir, Remote: "origin", PushTarget: target, Branch: "feat", AttestOnly: attestOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for _, target := range []string{"backup", ""} {
		res := run(target, false)
		if res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) || !strings.Contains(res.Findings[0].Why, "git reset --soft "+base[:12]) {
			t.Errorf("to %q: %+v", target, res)
		}
	}
	h.git("push", "-q", "--no-verify", "origin", "feat")
	h.commit("last", "c.txt", "c\n")
	for _, target := range []string{"backup", "", "origin"} {
		if res := run(target, false); res.Status != domain.StepPass {
			t.Errorf("both have it, to %q: %+v", target, res)
		}
	}
	h.git("remote", "add", "empty", t.TempDir())
	if res := run("", false); res.Status != domain.StepFail {
		t.Error("unknown target with a remote that has nothing passed")
	}
	if res := run("", true); res.Status != domain.StepPass {
		t.Errorf("--attest-only pushes to no other remote: %+v", res)
	}
}

// The refs of a remote say what its fetch URL has. A push URL can be another
// repository.
func TestCredentialsPush_APushURLToAnotherRepository(t *testing.T) {
	h := newHistory(t)
	c := h.commit("add", "a.env", fakeNpmToken()+"\n")
	h.commit("remove", "a.env", "")
	h.git("push", "-q", "--no-verify", "origin", "feat")
	h.commit("more", "b.txt", "b\n")
	h.passes()
	public := t.TempDir()
	h.git("init", "-q", "--bare", "-b", "main", public)
	h.git("remote", "set-url", "--push", "origin", public)
	res := h.check()
	if res.Status != domain.StepFail || len(res.Findings) != 2 || !strings.Contains(res.Findings[0].Message, c[:12]) || !strings.Contains(res.Findings[1].Message, "default branch") {
		t.Errorf("%+v", res)
	}
}

func TestRepositoryOf(t *testing.T) {
	same := []string{"https://example.com/o/r.git", "https://user:pw@example.com/o/r", "git@example.com:o/r.git", "ssh://git@Example.com:22/o/r.git/", "https://example.com:443/o/r\n"}
	for _, url := range same {
		if got := repositoryOf(url); got != "example.com/o/r" {
			t.Errorf("%s: %q", url, got)
		}
	}
	for _, url := range []string{"https://example.com/o/public.git", "https://example.com:8443/o/r.git", "https://other.example/o/r.git", "/srv/o/r.git", "../r.git"} {
		if repositoryOf(url) == "example.com/o/r" {
			t.Errorf("%s counts as the same", url)
		}
	}
}

// A file over the limit is not read, but what it had before is not new.
func TestCredentialsPush_ALargeFileThatShrinks(t *testing.T) {
	h := newHistory(t)
	h.git("switch", "-q", "main")
	h.commit("published", "big.txt", "T="+fakeNpmToken()+"\n"+strings.Repeat("x\n", maxScanBytes))
	h.git("push", "-q", "--no-verify", "origin", "main")
	h.git("switch", "-q", "feat")
	h.git("merge", "-q", "--ff-only", "main")
	h.commit("shrink", "big.txt", "T="+fakeNpmToken()+"\nsmall\n")
	h.commit("remove", "big.txt", "small\n")
	if res := h.check(); res.Status != domain.StepPass {
		t.Errorf("%+v", res.Findings)
	}
}

// The large file is new in this push and was not read, so the secret in it is
// new as well, and the first commit that shows it is reported.
func TestCredentialsPush_ANewLargeFileThatShrinks(t *testing.T) {
	h := newHistory(t)
	h.commit("large", "big.txt", "T="+fakeNpmToken()+"\n"+strings.Repeat("x\n", maxScanBytes))
	c := h.commit("shrink", "big.txt", "T="+fakeNpmToken()+"\nsmall\n")
	h.commit("remove", "big.txt", "")
	res := h.check()
	if res.Status != domain.StepFail || !strings.Contains(res.Findings[0].Message, c[:12]) || !strings.Contains(res.Findings[len(res.Findings)-1].Message, "big.txt") {
		t.Errorf("%s %+v", res.Status, res.Findings)
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestReadUpTo(t *testing.T) {
	if content, tooLarge, err := readUpTo(endless{}, 1000); err != nil || !tooLarge || content != nil {
		t.Errorf("without an end: %d bytes, %v, %v", len(content), tooLarge, err)
	}
	if content, tooLarge, err := readUpTo(strings.NewReader("1234"), 4); err != nil || tooLarge || string(content) != "1234" {
		t.Errorf("exactly the limit: %q, %v, %v", content, tooLarge, err)
	}
	if _, tooLarge, _ := readUpTo(strings.NewReader("12345"), 4); !tooLarge {
		t.Error("one more than the limit passed")
	}
}

// A link can lead to any file of the user, and a push sends only its text.
func TestCredentialsStep_FollowsNoLink(t *testing.T) {
	outside, dir := t.TempDir(), t.TempDir()
	writeFileAt(t, filepath.Join(outside, "secret.env"), fakeNpmToken()+"\n")
	writeFileAt(t, filepath.Join(outside, "big.bin"), strings.Repeat("x\n", maxScanBytes))
	writeFileAt(t, filepath.Join(dir, "real.env"), fakeNpmToken()+"\n")
	for name, target := range map[string]string{
		"file.env": filepath.Join(outside, "secret.env"), "big.env": filepath.Join(outside, "big.bin"),
		"folder": outside, "inside.env": "real.env",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("no links here: %v", err)
		}
	}
	// folder/secret.env was deleted when the link took the folder's place. A
	// note on the size of big.env would show that it was looked at.
	if res := runCredentials(t, dir, "file.env", "big.env", "folder", "folder/secret.env", "folder/big.bin"); res.Status != domain.StepPass || len(res.Findings) != 0 {
		t.Errorf("a link was followed: %+v", res)
	}
	if res := runCredentials(t, dir, "inside.env", "real.env"); len(res.Findings) != 1 || res.Findings[0].File != "real.env" {
		t.Errorf("want real.env once: %+v", res)
	}
}

// What the push sends of a link is its text, and that is read in the commits.
func TestCredentialsPush_ALinkIsItsText(t *testing.T) {
	outside := t.TempDir()
	writeFileAt(t, filepath.Join(outside, "secret.env"), fakeNpmToken()+"\n")
	h := newHistory(t)
	link := func(target string) {
		_ = os.Remove(filepath.Join(h.dir, "l"))
		if err := os.Symlink(target, filepath.Join(h.dir, "l")); err != nil {
			t.Skipf("no links here: %v", err)
		}
		h.git("add", "l")
		h.git("commit", "-q", "-m", "link")
	}
	link(filepath.Join(outside, "secret.env"))
	h.passes()
	link(fakeNpmToken())
	h.blames(h.git("rev-parse", "HEAD"), "l", 1, fakeNpmToken())
}
