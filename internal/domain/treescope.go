package domain

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Tree-scoped proofs (ADR 0010, #431). A tree scope is an extra, separately
// signed claim beside a record: "this run's verdict holds for any commit with
// this tree, under this fingerprint". It is written and honored only when the
// CALLER asks for the tree proof key; nothing in the commit under test can.

// ProofKey is what a proof is keyed by: the exact commit (the default and
// the only key before ADR 0010) or the tree plus the run's fingerprint.
type ProofKey string

const (
	// ProofKeyCommit binds a proof to one commit. The default.
	ProofKeyCommit ProofKey = "commit"
	// ProofKeyTree also lets a proof cover another commit with the same tree,
	// when its fingerprint matches and no step is commit-scoped.
	ProofKeyTree ProofKey = "tree"
	// ProofKeyEquivalent also lets the proof of a commit P cover a commit C
	// that differs from P only in its own metadata: the same tree and the
	// same ordered parents (ADR 0012). It is a verify key only: the proof it
	// lends is an ordinary commit-bound record.
	ProofKeyEquivalent ProofKey = "equivalent"
)

// ParseProofKey reads a --proof-key value. Empty means the default.
func ParseProofKey(s string) (ProofKey, error) {
	switch s {
	case "", string(ProofKeyCommit):
		return ProofKeyCommit, nil
	case string(ProofKeyTree):
		return ProofKeyTree, nil
	case string(ProofKeyEquivalent):
		return ProofKeyEquivalent, nil
	default:
		return "", fmt.Errorf("unknown proof key %q: use commit, tree or equivalent", s)
	}
}

// Tree-scope layouts. TreeScopeVersion is the one this warden writes;
// version 2 adds the operator's global configuration to the fingerprint (ADR
// 0013 §2). A verifier reads both and refuses any other: a scope it cannot
// read is not one it may honor. An older warden reads only version 1, so it
// refuses a version 2 scope and reuses nothing from it.
const (
	TreeScopeVersionV1 = 1
	TreeScopeVersion   = 2
)

// TreeScopeSignatureContext prefixes the tree-scope signing payload, so that
// signature lives in its own domain: a record payload is a JSON object, a
// timings payload has its own prefix, and none can be replayed as another.
const TreeScopeSignatureContext = "warden-tree-scope-v1\n"

// ToolProbe is one executable a step's command starts, as the run found it:
// the name the command used, the path it resolved to, and the SHA-256 of the
// file there. Path and Digest are empty when the name did not resolve.
type ToolProbe struct {
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// Fingerprint is everything besides the tree that a tree-scoped verdict
// depends on and that warden can observe (ADR 0010 §4).
type Fingerprint struct {
	WardenVersion string `json:"warden_version"`
	// Policy is PolicyDigest of the resolved policy the run gated under.
	Policy string `json:"policy_digest"`
	// Tools are the executables the steps' commands start, sorted by name.
	Tools []ToolProbe `json:"tools"`
	// Platform is GOOS/GOARCH of the warden that ran the gate.
	Platform string `json:"platform"`
	// Runner is the identity the caller declared for this runner; it may be
	// empty, and then must be empty at verify time too.
	Runner string `json:"runner,omitempty"`
	// OperatorConfig is the digest of the operator's global warden
	// configuration the run read (ADR 0013 §2): settings outside the tree
	// that can change a verdict. Empty in scopes written before it existed,
	// and omitempty so their bytes are unchanged.
	OperatorConfig string `json:"operator_config,omitempty"`
}

// Mismatches names every component in which other differs from f, or nil
// when they are equal. A tool is named "toolchain: <name>".
func (f Fingerprint) Mismatches(other Fingerprint) []string {
	var out []string
	if f.WardenVersion != other.WardenVersion {
		out = append(out, "warden version")
	}
	if f.Policy != other.Policy {
		out = append(out, "policy")
	}
	if f.Platform != other.Platform {
		out = append(out, "platform")
	}
	if f.Runner != other.Runner {
		out = append(out, "runner")
	}
	if f.OperatorConfig != other.OperatorConfig {
		out = append(out, "operator configuration")
	}
	mine := map[string]ToolProbe{}
	for _, t := range f.Tools {
		mine[t.Name] = t
	}
	theirs := map[string]ToolProbe{}
	for _, t := range other.Tools {
		theirs[t.Name] = t
	}
	var tools []string
	for name, t := range mine {
		if o, ok := theirs[name]; !ok || o != t {
			tools = append(tools, name)
		}
	}
	for name := range theirs {
		if _, ok := mine[name]; !ok {
			tools = append(tools, name)
		}
	}
	slices.Sort(tools)
	for _, name := range tools {
		out = append(out, "toolchain: "+name)
	}
	return out
}

// TreeScope is the claim a tree-scoped proof adds to its record. It sits
// OUTSIDE the record's SigningPayload, so an older verifier sees a plain
// commit-bound proof, and is signed separately by the record's key (see
// TreeScopeSigningPayload).
type TreeScope struct {
	Version int `json:"version"`
	// Tree is the tree of the record's commit, as git reported it to the run.
	Tree        string      `json:"tree"`
	Fingerprint Fingerprint `json:"fingerprint"`
	// CommitScoped lists the run's steps whose verdict depends on the commit
	// rather than the tree. A scope listing any is never reusable; it is
	// recorded so the note says why.
	CommitScoped []StepName `json:"commit_scoped,omitempty"`
	Signature    string     `json:"signature,omitempty"`
}

// Readable reports whether this warden can read the scope's layout.
func (s TreeScope) Readable() bool {
	return s.Version == TreeScopeVersionV1 || s.Version == TreeScopeVersion
}

// BindsOperatorConfig reports whether the scope's fingerprint covers the
// operator's global configuration. A version 1 scope predates it, so it
// says nothing about that configuration, and a rechecked note may not rest
// on it (ADR 0013 §2).
func (s TreeScope) BindsOperatorConfig() bool { return s.Version >= TreeScopeVersion }

// treeScopeBinding is what a tree-scope signature covers: the digest of the
// record's whole signed payload, and the scope without its signature.
type treeScopeBinding struct {
	RecordDigest string    `json:"record_digest"`
	TreeScope    TreeScope `json:"tree_scope"`
}

// TreeScopeSigningPayload is the byte string a tree-scope signature covers. It
// binds the scope to every signed byte of this one record, so the scope cannot
// be moved to another note and any edit to the record voids it. A record
// without a scope has no payload.
func (r RunRecord) TreeScopeSigningPayload() ([]byte, error) {
	if r.TreeScope == nil {
		return nil, nil
	}
	payload, err := r.SigningPayload()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(payload)
	scope := *r.TreeScope
	scope.Signature = ""
	body, err := json.Marshal(treeScopeBinding{RecordDigest: fmt.Sprintf("sha256:%x", sum), TreeScope: scope})
	if err != nil {
		return nil, err
	}
	return append([]byte(TreeScopeSignatureContext), body...), nil
}

// TreeScopeSigned reports whether the record is signed and its tree scope
// carries a valid signature over TreeScopeSigningPayload by the record's own
// key. It says nothing about whether that key is trusted.
func (r RunRecord) TreeScopeSigned() bool {
	if r.Statement != nil {
		return r.TreeScope != nil && r.VerifySignature() // taken from the statement itself
	}
	if r.TreeScope == nil || r.TreeScope.Signature == "" || r.PublicKey == "" || r.Signature == "" {
		return false
	}
	payload, err := r.TreeScopeSigningPayload()
	if err != nil || payload == nil {
		return false
	}
	return verifyBy(r.Algorithm, r.PublicKey, r.TreeScope.Signature, payload)
}

// PolicyDigest is the digest of a resolved policy as a tree scope binds it.
// The risk class is left out: it acts only through the rules it matches, and
// those are bound through MatchedRules and the fields they set.
func PolicyDigest(p ResolvedPolicy) (string, error) {
	p.Risk = ""
	return DigestJSON(p)
}

// contextVarRe matches the WARDEN_* variables that carry the commit's
// context (branch and diff) into a step's environment.
var contextVarRe = regexp.MustCompile(`WARDEN_(BRANCH|CHANGED_FILES|FILES_TOUCHED|LINES_CHANGED)\b`)

// CommitScoped reports whether step s's verdict can depend on the commit
// rather than only on its tree (ADR 0010 §5). It FAILS CLOSED: a step warden
// cannot see into (a script, a make target, an interpreter, an external step
// binary) is commit-scoped unless the repo declared it tree_safe. Every shell
// step is handed WARDEN_BRANCH and WARDEN_CHANGED_FILES, so an opaque step
// could behave differently on another branch without any visible sign. A
// false "commit-scoped" costs a rerun; a false "tree-scoped" lets a verdict
// stand for a commit nobody checked.
func (p ResolvedPolicy) CommitScoped(s StepName) bool {
	switch {
	case s == StepPush:
		return false // the publication action, not a check
	case s == StepRebase, s == StepCredentials:
		return true // reads the remote branch; reads the change's diff
	case s.IsAgentStep(), p.AgentFor(s) != "":
		return true // an agent reviews the change, not the tree
	case s == StepSecurityScan && p.SecurityScan.ResolvedMode() == ScanModeDelta:
		return true // measures against a base
	case p.CommitScopedSteps[s]:
		return true
	}
	cmd := p.Commands[string(s)]
	// What the command visibly reads: no declaration overrides these.
	if contextVarRe.MatchString(cmd) || readsHistory(cmd) {
		return true
	}
	if strings.TrimSpace(cmd) == "" {
		// A built-in without a command is warden's own code; a custom step
		// without one runs an external warden-step-* binary, handed the
		// branch and the diff.
		return !s.IsBuiltin() && !p.TreeSafeSteps[s]
	}
	return opaqueCommand(cmd) && !p.TreeSafeSteps[s]
}

// CommitScopedSteps lists the policy's commit-scoped steps in run order.
func CommitScopedSteps(p ResolvedPolicy) []StepName {
	var out []StepName
	for _, s := range p.Steps {
		if p.CommitScoped(s) {
			out = append(out, s)
		}
	}
	return out
}

// simpleCommand is one command of a shell line: the wrappers in front of it
// that are executables of their own (env, timeout, nice, xargs…) and the
// command they run, with its arguments.
type simpleCommand struct {
	wrappers []string
	name     string
	args     []string
}

// shellKeywords start no executable and are skipped to reach the command
// they introduce. Their own options are skipped with them.
var shellKeywords = map[string]bool{
	"exec": true, "if": true, "then": true, "else": true, "elif": true, "while": true,
	"until": true, "do": true, "!": true, "{": true, "time": true, "command": true, "builtin": true,
}

// wrapperArgFlags lists, per executable wrapper, the options that take a
// separate argument; every other "-x" word is a flag on its own. positional
// is how many non-option words the wrapper takes before the command
// (timeout's duration).
var wrapperArgFlags = map[string]struct {
	flags      map[string]bool
	positional int
}{
	"env":     {flags: map[string]bool{"-u": true, "--unset": true, "-C": true, "--chdir": true, "-S": true, "--split-string": true}},
	"timeout": {flags: map[string]bool{"-s": true, "--signal": true, "-k": true, "--kill-after": true}, positional: 1},
	"nice":    {flags: map[string]bool{"-n": true, "--adjustment": true}},
	"nohup":   {},
	"xargs": {flags: map[string]bool{"-n": true, "-I": true, "-P": true, "-L": true, "-d": true, "-E": true,
		"-s": true, "-a": true, "--max-args": true, "--max-procs": true, "--delimiter": true, "--arg-file": true}},
	"stdbuf": {flags: map[string]bool{"-i": true, "-o": true, "-e": true}},
	"ionice": {flags: map[string]bool{"-c": true, "-n": true}},
}

// shellBuiltins start no executable of their own, so there is nothing on
// PATH to fingerprint. ".", "source", "eval" and "trap" are absent on
// purpose: they run other code, and opaqueCommand must see them.
var shellBuiltins = map[string]bool{
	"cd": true, "export": true, "set": true, "unset": true, "exit": true, "true": true,
	"false": true, ":": true, "echo": true, "fi": true, "done": true, "}": true, "for": true,
	"case": true, "esac": true, "return": true, "shift": true, "local": true, "readonly": true,
	"read": true, "printf": true, "pwd": true, "wait": true, "umask": true, "ulimit": true,
	"type": true, "hash": true, "getopts": true, "times": true, "break": true, "continue": true,
	"let": true, "declare": true, "typeset": true, "alias": true, "unalias": true, "[[": true, "]]": true,
}

// substitution replaces a command substitution in the outer line. It starts
// with "$", so in command position it reads as a dynamic word (see dynamic).
const substitution = "$SUBST"

// simpleCommands reads a shell line into its simple commands. Command
// substitutions ($(…) and backticks) are lifted out and read as lines of
// their own, and stand in the outer line as a dynamic word. The rest is
// split at `&&`, `||`, `|`, `&`, `;`, newlines and parentheses, outside
// quotes. A `find … -exec CMD` target is read as a command too. It is a
// reading of the text, not a shell: it errs towards seeing more commands,
// and a command word it cannot read literally is dynamic, which is opaque.
func simpleCommands(cmd string) []simpleCommand {
	outer, inner := liftSubstitutions(cmd)
	var out []simpleCommand
	for _, segment := range splitOperators(outer) {
		if c, ok := parseSimpleCommand(shellWords(segment)); ok {
			out = append(out, c)
			out = append(out, execTargets(c)...)
		}
	}
	for _, line := range inner {
		out = append(out, simpleCommands(line)...)
	}
	return out
}

// liftSubstitutions returns line with each command substitution replaced by
// the substitution placeholder, and the substitutions' contents. Arithmetic
// $((…)) is replaced too, and runs nothing. Single quotes are respected.
func liftSubstitutions(line string) (outer string, inner []string) {
	var b strings.Builder
	single := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case single:
			if c == '\'' {
				single = false
			}
			b.WriteByte(c)
		case c == '\'':
			single = true
			b.WriteByte(c)
		case c == '\\' && i+1 < len(line):
			b.WriteByte(c)
			b.WriteByte(line[i+1])
			i++
		case c == '$' && strings.HasPrefix(line[i:], "$(("):
			end := matchParen(line, i+1)
			b.WriteString(substitution)
			i = end
		case c == '$' && i+1 < len(line) && line[i+1] == '(':
			end := matchParen(line, i+1)
			inner = append(inner, line[i+2:min(end, len(line))])
			b.WriteString(substitution)
			i = end
		case c == '`':
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				end = len(line) - i - 1
			}
			inner = append(inner, line[i+1:i+1+end])
			b.WriteString(substitution)
			i += end + 1
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), inner
}

// matchParen returns the index of the ')' closing the '(' at open, or the
// line's end when it is unbalanced.
func matchParen(line string, open int) int {
	depth := 0
	for i := open; i < len(line); i++ {
		switch line[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(line)
}

// splitOperators splits a line at the shell's command separators outside
// quotes. An escaped `\;` (find's terminator) is not a separator.
func splitOperators(line string) []string {
	var out []string
	var b strings.Builder
	single, double := false, false
	flush := func() { out = append(out, b.String()); b.Reset() }
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case single:
			single = c != '\''
		case c == '\\' && i+1 < len(line):
			b.WriteByte(c)
			i++
			c = line[i]
		case double:
			double = c != '"'
		case c == '\'':
			single = true
		case c == '"':
			double = true
		case c == '&' && redirection(line, i):
			// 2>&1, >&2, &>file: part of a redirection, not a separator.
		case c == '&' || c == '|' || c == ';' || c == '\n' || c == '(' || c == ')':
			flush()
			continue
		}
		b.WriteByte(c)
	}
	flush()
	return out
}

// redirection reports whether the '&' at i belongs to a redirection
// operator (>&, <&, &>) rather than separating commands.
func redirection(line string, i int) bool {
	return (i > 0 && (line[i-1] == '>' || line[i-1] == '<')) || (i+1 < len(line) && line[i+1] == '>')
}

// shellWords splits a segment into words with their quotes stripped.
func shellWords(segment string) []string {
	var words []string
	for _, w := range strings.Fields(segment) {
		if w = strings.Trim(w, `"'`); w != "" {
			words = append(words, w)
		}
	}
	return words
}

// execTargets reads the commands a `find` runs with -exec, -execdir, -ok or
// -okdir, up to its `;` or `+` terminator.
func execTargets(c simpleCommand) []simpleCommand {
	if c.name != "find" {
		return nil
	}
	var out []simpleCommand
	for k, a := range c.args {
		if a != "-exec" && a != "-execdir" && a != "-ok" && a != "-okdir" {
			continue
		}
		var words []string
		for _, w := range c.args[k+1:] {
			if w == `\;` || w == ";" || w == "+" {
				break
			}
			words = append(words, w)
		}
		if t, ok := parseSimpleCommand(words); ok {
			out = append(out, t)
		}
	}
	return out
}

// dynamic reports whether a command word is not a literal name: a variable,
// a parameter expansion or a substitution. What it runs is decided at run
// time, so warden cannot say.
func dynamic(word string) bool { return strings.ContainsAny(word, "$`") }

// parseSimpleCommand skips assignments, keywords and executable wrappers
// (recording the wrappers) to reach the command that actually runs.
func parseSimpleCommand(words []string) (simpleCommand, bool) {
	var c simpleCommand
	i := 0
	for i < len(words) {
		w := words[i]
		switch {
		case isAssignment(w):
			i++
		case shellKeywords[w]:
			i++
			for i < len(words) && strings.HasPrefix(words[i], "-") {
				i++ // time -p, command -p
			}
		default:
			spec, wrapper := wrapperArgFlags[w]
			if !wrapper {
				c.name, c.args = w, words[i+1:]
				return c, true
			}
			c.wrappers = append(c.wrappers, w)
			i++
			positional := spec.positional
			for i < len(words) {
				a := words[i]
				switch {
				case a == "--":
					i++
				case strings.HasPrefix(a, "-") && len(a) > 1:
					i++
					if spec.flags[a] && !strings.Contains(a, "=") {
						i++ // the option's argument
					}
					continue
				case isAssignment(a) && w == "env":
					i++
					continue
				case positional > 0:
					positional--
					i++
					continue
				}
				break
			}
		}
	}
	return c, len(c.wrappers) > 0
}

// CommandExecutables names the executables a shell command line starts, in
// first-use order, for the tool probe: each wrapper (env, timeout, nice,
// xargs…) and the command behind it. Keywords, builtins and paths are left
// out; a path names a file in the tree, which the tree hash covers. What a
// script or wrapper target starts in turn is not seen (ADR 0010).
func CommandExecutables(cmd string) []string {
	var out []string
	add := func(name string) {
		if name != "" && !dynamic(name) && !shellBuiltins[name] && !strings.Contains(name, "/") && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, c := range simpleCommands(cmd) {
		for _, w := range c.wrappers {
			add(w)
		}
		add(c.name)
	}
	return out
}

// historySafeGit are git subcommands that read only the worktree, the index
// or HEAD's tree, which is the tree. Every other subcommand, an alias
// included, is taken to read history or refs.
var historySafeGit = map[string]bool{
	"diff": true, "diff-files": true, "diff-index": true, "status": true, "ls-files": true,
	"ls-tree": true, "grep": true, "check-ignore": true, "check-attr": true, "hash-object": true,
	"version": true,
}

// gitArgOptions are git's global options that take a separate argument.
var gitArgOptions = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true,
	"--config-env": true, "--exec-path": true, "--super-prefix": true,
}

// ReadsTheCommit reports whether cmd visibly reads more than the tree: a git
// command that can read history or refs, such as `git rev-parse HEAD`,
// `git log -1` or `git describe`, which is how a step stamps the commit's id
// or message. It sees only the command line: an opaque command (a script, a
// make target) can read the commit without showing it.
func ReadsTheCommit(cmd string) bool { return readsHistory(cmd) }

// readsHistory reports whether any git command in cmd can read history or
// refs: a subcommand outside historySafeGit, or git with none at all.
func readsHistory(cmd string) bool {
	for _, c := range simpleCommands(cmd) {
		if c.name != "git" {
			continue
		}
		sub := ""
		for i := 0; i < len(c.args); i++ {
			a := c.args[i]
			if strings.HasPrefix(a, "-") {
				if gitArgOptions[a] {
					i++
				}
				continue
			}
			sub = a
			break
		}
		if !historySafeGit[sub] {
			return true
		}
	}
	return false
}

// opaqueRunners run code warden cannot read from the command line: build
// and task runners, package-manager scripts, shells and interpreters.
var opaqueRunners = map[string]bool{
	"make": true, "gmake": true, "just": true, "task": true, "mage": true,
	"npm": true, "pnpm": true, "yarn": true, "npx": true, "bun": true, "bunx": true, "deno": true,
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "ruby": true, "perl": true, "php": true,
	".": true, "source": true, "eval": true, "trap": true,
}

// opaqueCommand reports whether cmd runs code warden cannot see into: a path
// (a script in the tree), a runner from opaqueRunners, `go run`, `cargo run`,
// or a command word that is not a literal name ($GIT, ${GIT:-git}, $(…)).
func opaqueCommand(cmd string) bool {
	for _, c := range simpleCommands(cmd) {
		sub := ""
		if len(c.args) > 0 {
			sub = c.args[0]
		}
		switch {
		case strings.Contains(c.name, "/"), opaqueRunners[c.name], dynamic(c.name):
			return true
		case (c.name == "go" || c.name == "cargo") && sub == "run":
			return true
		}
	}
	return false
}

// isAssignment reports whether word is a NAME=value prefix.
func isAssignment(word string) bool {
	i := strings.IndexByte(word, '=')
	if i <= 0 {
		return false
	}
	for _, c := range word[:i] {
		if c != '_' && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// TreeReuseObstacles names what keeps a run under p from yielding a reusable
// tree proof, or nil when nothing does. Prover and verifier both use it: the
// run reports it, and verify refuses on it.
func TreeReuseObstacles(p ResolvedPolicy) []string {
	var out []string
	if steps := CommitScopedSteps(p); len(steps) > 0 {
		names := make([]string, len(steps))
		for i, s := range steps {
			names[i] = string(s)
		}
		out = append(out, "commit-scoped steps: "+strings.Join(names, ", "))
	}
	if p.Execution.ContainerEnabled() && !strings.Contains(p.Execution.Image, "@sha256:") {
		// A tag can move. The run's own environment record holds the image it
		// used, but verify cannot see what the tag names now without the engine.
		out = append(out, "container image "+p.Execution.Image+" is not pinned by digest")
	}
	return out
}
