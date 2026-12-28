package steps

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// CredentialsStep refuses a push whose changed files carry something that looks
// like a live credential.
//
// It exists because of a specific, repeatable trap: a JS step fails for want of
// dependencies, installing them needs auth for a private registry, and the
// command every guide reaches for —
//
//	npm config set //npm.pkg.github.com/:_authToken "$(gh auth token)"
//
// — writes a real token into .npmrc, which most repos TRACK with a
// `${NODE_AUTH_TOKEN}` placeholder in it. The path of least resistance out of a
// red gate therefore ends with a credential staged for commit. A gate should not
// have a happy path that leaks a secret, so warden checks for it itself rather
// than leaving it to an optional recipe.
//
// Scope is deliberately narrow. Only files the change touched are read, and only
// patterns whose shape is unmistakably a credential are matched — a token
// issuer's own prefix, or a PEM private key header. Broad entropy heuristics are
// what make secret scanners hated; a check that cries wolf gets deleted, and
// then it catches nothing. For real coverage (history, entropy, dozens of
// providers) point the `gitleaks` recipe at the repo: `warden recipes gitleaks`.
type CredentialsStep struct{}

// NewCredentialsStep returns the built-in credential check.
func NewCredentialsStep() CredentialsStep { return CredentialsStep{} }

func (CredentialsStep) Name() domain.StepName { return domain.StepCredentials }

// credentialPattern is one recognizable credential shape.
type credentialPattern struct {
	// id is the stable rule identifier reported on the finding. It is separate
	// from name because a rule id is what people search, waive and baseline by:
	// deriving it from the display text would silently invalidate every existing
	// waiver the moment someone reworded the message.
	id string
	// name is what the developer is told they are about to publish.
	name string
	// re finds it. For a token, its first group is the token itself.
	re *regexp.Regexp
	// starts are fixed texts, one of which every match contains. Looking for
	// them first makes the search many times faster.
	starts []string
	// follows is set for a private key: the pattern is only its header, and
	// follows says whether a key stands behind it.
	follows func(after []byte) bool
}

// tokenStart is what may stand before a token: anything that is no part of a
// word, so that the sk- in task- begins none, or a sign that is written out and
// ends in a letter or digit, such as the line break in "\nghp_": \n, \012, \x0a,
// \u000a, %0A, =0A in a mail, and the end of a terminal color, [0m.
const tokenStart = `(?:\b|\\(?:[nrtfve]|[0-7]{1,3}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|U[0-9A-Fa-f]{8})|%(?:25)*[0-9A-Fa-f]{2}|=[0-9A-F]{2}|\[[0-9;]*m)`

// token is the pattern for a token of this shape.
func token(shape string) *regexp.Regexp { return regexp.MustCompile(tokenStart + `(` + shape + `)`) }

// credentialPatterns are keyed on issuer-assigned prefixes and fixed headers,
// not on entropy or on variable names. Each one is a string that essentially
// cannot occur by accident: if it is in the tree, a credential is in the tree.
var credentialPatterns = []credentialPattern{
	// GitHub's token formats, all prefix-tagged since 2021 precisely so they can
	// be recognized. This is the one the .npmrc trap produces.
	{"github-token", "GitHub token", token(`gh[pousr]_[A-Za-z0-9]{36,}`), []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, nil},
	{"github-pat", "GitHub fine-grained token", token(`github_pat_[A-Za-z0-9_]{60,}`), []string{"github_pat_"}, nil},
	{"aws-access-key-id", "AWS access key id", token(`(?:AKIA|ASIA)[0-9A-Z]{16}\b`), []string{"AKIA", "ASIA"}, nil},
	{"slack-token", "Slack token", token(`xox[abprs]-[0-9A-Za-z-]{10,}`), []string{"xox"}, nil},
	{"anthropic-api-key", "Anthropic API key", token(`sk-ant-[A-Za-z0-9_-]{20,}`), []string{"sk-ant-"}, nil},
	{"openai-api-key", "OpenAI API key", token(`sk-(?:(?:proj|svcacct|admin)-[A-Za-z0-9_-]{40,}|(?:proj-)?[A-Za-z0-9]{32,})`), []string{"sk-"}, nil},
	{"google-api-key", "Google API key", token(`AIza[0-9A-Za-z_-]{34}(?:[0-9A-Za-z_]\b|-\B)`), []string{"AIza"}, nil},
	{"stripe-secret-key", "Stripe secret key", token(`[rs]k_live_[0-9A-Za-z]{16,}`), []string{"k_live_"}, nil},
	{"npm-token", "npm access token", token(`npm_[A-Za-z0-9]{36}\b`), []string{"npm_"}, nil},
	{"age-secret-key", "age secret key", regexp.MustCompile(`(AGE-SECRET-KEY-(?:PQ-)?1[0-9A-Z]{50,})`), []string{"AGE-SECRET-KEY-"}, nil},
	{"private-key", "private key", regexp.MustCompile(`-{4,5} ?BEGIN [A-Za-z0-9 _-]{0,64}PRIVATE KEY(?: BLOCK)? ?-{4,5}`), []string{"PRIVATE KEY"}, keyFollows},
	{"putty-private-key", "PuTTY private key", regexp.MustCompile(`PuTTY-User-Key-File-\d+:`), []string{"PuTTY-User-Key-File-"}, puttyKeyFollows},
}

// dummyRe matches a credential-shaped string that announces itself as fake:
// AWS's documented AKIA…EXAMPLE key, a row of Xs, "changeme". It is applied
// to the MATCHED TOKEN rather than to the whole line, so a comment that happens
// to contain the word "example" cannot smuggle a real key past the check.
var dummyRe = regexp.MustCompile(`(?i)example|placeholder|redacted|changeme|xxxx|yourtoken|dummy|notreal`)

// maxScanBytes caps how much of a file is read. A credential lives on a line of
// config or source; a file larger than this is a build artifact, a fixture or a
// vendored blob, and reading it wholesale would cost more than it can find.
const maxScanBytes = 1 << 20 // 1 MiB

// Run reads the changed files as they are now and, at pre-push, what each new
// commit adds: a secret a later commit removed again leaves with the push too.
func (s CredentialsStep) Run(ctx context.Context, sc application.StepContext) (domain.StepResult, error) {
	res := domain.StepResult{Step: domain.StepCredentials, Status: domain.StepPass, Summary: "credentials: no secrets in the changed files"}
	var pushed pushSecrets
	if sc.Hook == domain.PrePush {
		var err error
		if pushed, err = secretsOfPush(ctx, sc); err != nil {
			res.Status, res.Summary = domain.StepFail, "credentials: the commits of this push could not be read"
			res.Findings = []domain.Finding{{
				Severity: domain.SeverityHigh, Rule: "credentials/unread-commits",
				Message: "the new commits of this push could not be read, so nothing says that they hold no secret: " + err.Error(),
			}}
			return res, nil
		}
		res.Summary += " and commits"
		res.Findings = pushed.findings
	}
	unread := pushed.unread
	for _, rel := range sc.Diff.Paths {
		found, tooLarge := scanFile(sc.WorktreeDir, rel)
		if tooLarge && !slices.Contains(unread, rel) {
			unread = append(unread, rel)
		}
		line := 0
		for _, f := range found {
			if f.line == line || pushed.reported[pushSecret{rel, f.text}] {
				continue // one finding per line is enough to stop the push
			}
			line = f.line
			res.Findings = append(res.Findings, f.finding(rel, "looks like a live "+f.kind()+". A tracked file must "+
				"not carry a credential — move it to an environment variable (for npm: export "+
				"NODE_AUTH_TOKEN, never `npm config set …_authToken`, which writes the token "+
				"into .npmrc). If this is a false positive, drop `credentials` from steps in .warden.yaml.",
				"A credential in a tracked file is readable by everyone with access to the repo "+
					"the moment it is pushed, and stays in the history after it is deleted. Treat it "+
					"as already compromised: rotate it at the issuer first, then remove it here."))
		}
	}
	if len(res.Findings) > 0 { // before the notes, which stop nothing
		res.Status, res.Summary = domain.StepFail, "credentials: possible secret in a tracked file"
	}
	if pushed.shallow > 0 {
		res.Findings = append(res.Findings, note(fmt.Sprintf("credentials: this clone is shallow, so %d commit(s) at its edge were not read: "+
			"without their parents nothing says what they added. They came from the remote. `git fetch --unshallow` completes the clone.", pushed.shallow)))
	}
	if pushed.elsewhere > 0 {
		res.Findings = append(res.Findings, note(fmt.Sprintf("credentials: %d commit(s) were not read, because they are on a remote's default branch already.", pushed.elsewhere)))
	}
	if len(unread) > 0 {
		res.Findings = append(res.Findings, note("credentials: not read, because over 1 MiB: "+firstFew(unread)))
	}
	return res, nil
}

// firstFew names the first paths and counts the rest.
func firstFew(paths []string) string {
	const named = 3
	if len(paths) > named {
		return fmt.Sprintf("%s and %d more", strings.Join(paths[:named], ", "), len(paths)-named)
	}
	return strings.Join(paths, ", ")
}

// secret is one credential-shaped text in a file.
type secret struct {
	pattern *credentialPattern
	line    int
	// text tells this secret from another of its kind; shown is the match.
	text, shown string
}

// finding reports the secret. Deliberately NO Fix: every other remediation
// warden offers is a command that resolves the finding; here the first correct
// step is rotating the credential at its issuer, which warden cannot do and must
// not appear to have done.
func (f secret) finding(path, message, why string) domain.Finding {
	return domain.Finding{Severity: domain.SeverityHigh, File: path, Line: f.line, Rule: "credentials/" + f.pattern.id, Message: message, Why: why}
}

// scanFile finds the secrets in one changed file. A file that cannot be read —
// deleted by the change, renamed, unreadable — is silently skipped: this step's
// job is to catch a specific mistake, not to second-guess the worktree, and an
// I/O error must never block a push. So is everything that is not an ordinary
// file, links included: a link can lead to any file of the user or to one that
// never answers, a push sends only its text, and a changed file it leads to is
// checked under its own path.
func scanFile(worktreeDir, rel string) (found []secret, tooLarge bool) {
	// A path from the diff is repo-relative and must stay inside the worktree;
	// refuse anything that escapes rather than reading an arbitrary file.
	full := filepath.Join(worktreeDir, filepath.Clean(rel))
	if worktreeDir != "" && !strings.HasPrefix(full, filepath.Clean(worktreeDir)+string(os.PathSeparator)) {
		return nil, false
	}
	info, err := lstatWithin(worktreeDir, filepath.Clean(rel))
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	if info.Size() > maxScanBytes {
		return nil, true
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	content, tooLarge, err := readUpTo(f, maxScanBytes)
	if err != nil || tooLarge {
		return nil, tooLarge
	}
	return secretsIn(content), false
}

// lstatWithin describes rel in dir and follows no link on the way: the path of a
// deleted file can lead through a link that took the place of its folder.
func lstatWithin(dir, rel string) (os.FileInfo, error) {
	for i := range len(rel) {
		if !os.IsPathSeparator(rel[i]) || i == 0 {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, rel[:i]))
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is no folder", rel[:i])
		}
	}
	return os.Lstat(filepath.Join(dir, rel))
}

// readUpTo reads r whole, or says that it holds more than limit. The size a file
// reports is no bound: it can grow while it is read.
func readUpTo(r io.Reader, limit int64) (content []byte, tooLarge bool, err error) {
	content, err = io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(content)) > limit {
		return nil, true, nil
	}
	return content, false, nil
}

// secretsIn finds every secret in content, in the order of its lines.
func secretsIn(content []byte) []secret {
	var found []secret
	if len(patternsIn(content)) == 0 {
		return nil
	}
	rest := content
	for n := 1; len(rest) > 0; n++ {
		line, after, _ := bytes.Cut(rest, []byte("\n"))
		if patterns := patternsIn(line); len(patterns) > 0 {
			for _, p := range patterns {
				if p.follows != nil {
					found = append(found, keysIn(p, n, line, rest)...)
					continue
				}
				// ${NAME} holds no token, but ${NAME:-token} does: so the whole line counts.
				for _, m := range p.re.FindAllSubmatch(line, -1) {
					if text := string(m[1]); !dummyRe.MatchString(text) {
						found = append(found, secret{pattern: p, line: n, text: text, shown: text})
					}
				}
			}
		}
		rest = after
	}
	return found
}

// keysIn finds the private keys whose header is on line, with which rest begins.
// A word for a made-up value hides none: it could stand beside a real key.
func keysIn(p *credentialPattern, n int, line, rest []byte) []secret {
	var found []secret
	for _, m := range p.re.FindAllIndex(line, -1) {
		if p.follows(rest[m[1]:]) {
			found = append(found, secret{pattern: p, line: n, text: keyText(rest[m[0]:], m[1]-m[0]), shown: string(line[m[0]:m[1]])})
		}
	}
	return found
}

// patternsIn are the patterns that content can match at all.
func patternsIn(content []byte) []*credentialPattern {
	var out []*credentialPattern
	for i := range credentialPatterns {
		p := &credentialPatterns[i]
		if slices.ContainsFunc(p.starts, func(s string) bool { return bytes.Contains(content, []byte(s)) }) {
			out = append(out, p)
		}
	}
	return out
}

// publicPrefixRe is what an issuer puts in front of every credential of a kind.
// It says which kind it is and nothing about the value.
var publicPrefixRe = regexp.MustCompile(`^(?:gh[pousr]_|github_pat_|AKIA|ASIA|xox[abprs]-|sk-ant-|sk-proj-|sk-|AIza|[rs]k_live_|npm_|AGE-SECRET-KEY-(?:PQ-)?1)`)

// kind names a secret for people: what it is and its public prefix. No character
// of the value is printed: the text goes to terminals, CI logs and warden's own
// run record.
func (f secret) kind() string {
	if prefix := publicPrefixRe.FindString(f.shown); prefix != "" {
		return f.pattern.name + " (" + prefix + "…)"
	}
	return f.pattern.name
}
