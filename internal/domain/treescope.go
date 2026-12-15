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
)

// ParseProofKey reads a --proof-key value. Empty means the default.
func ParseProofKey(s string) (ProofKey, error) {
	switch s {
	case "", string(ProofKeyCommit):
		return ProofKeyCommit, nil
	case string(ProofKeyTree):
		return ProofKeyTree, nil
	default:
		return "", fmt.Errorf("unknown proof key %q: use commit or tree", s)
	}
}

// TreeScopeVersion is the only tree-scope layout this warden reads. A verifier
// refuses any other: a scope it cannot read is not one it may honor.
const TreeScopeVersion = 1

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

// historyGitRe matches git commands that read history or refs rather than
// the checked-out tree. `git diff` and `git status` are not here: run in the
// worktree they compare against HEAD's tree, which is the tree.
var historyGitRe = regexp.MustCompile(`\bgit\s+(?:-\S+\s+)*(log|describe|rev-list|rev-parse|show|merge-base|cherry|shortlog|blame|notes|verify-commit|verify-tag|name-rev|reflog|for-each-ref|tag|branch|cat-file)\b`)

// CommitScoped reports whether step s's verdict can depend on the commit
// rather than only on its tree (ADR 0010 §5). It errs towards yes: a false
// "commit-scoped" costs a rerun, a false "tree-scoped" lets a verdict stand
// for a commit nobody checked.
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
	return contextVarRe.MatchString(cmd) || historyGitRe.MatchString(cmd)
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

// shellBuiltins are words in command position that start no executable of
// their own, so there is nothing on PATH to fingerprint.
var shellBuiltins = map[string]bool{
	"cd": true, "export": true, "set": true, "unset": true, "exit": true, "true": true,
	"false": true, ":": true, "echo": true, "exec": true, "eval": true, ".": true,
	"source": true, "if": true, "then": true, "else": true, "fi": true, "for": true,
	"do": true, "done": true, "while": true, "!": true, "{": true, "}": true,
}

// CommandExecutables names the executables a shell command line starts, in
// first-use order, for the tool probe. It reads command position after each
// `&&`, `||`, `|`, `;`, newline, `(` and `$(`, and skips variable
// assignments, shell builtins and paths (a path names a file in the tree,
// which the scope's tree hash covers). It is a reading of the text, not a
// shell: what a script starts in turn is not seen (ADR 0010, Consequences).
func CommandExecutables(cmd string) []string {
	r := strings.NewReplacer("&&", "\n", "||", "\n", "|", "\n", ";", "\n", "$(", "\n", "(", "\n", ")", "\n", "`", "\n")
	var out []string
	for _, segment := range strings.Split(r.Replace(cmd), "\n") {
		for _, word := range strings.Fields(segment) {
			word = strings.Trim(word, `"'`)
			if word == "" || isAssignment(word) {
				continue
			}
			if !shellBuiltins[word] && !strings.Contains(word, "/") && !slices.Contains(out, word) {
				out = append(out, word)
			}
			break
		}
	}
	return out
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
