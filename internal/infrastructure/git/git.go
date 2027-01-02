// Package git is a thin wrapper over the git CLI (via os/exec). Warden shells
// out to git rather than embedding a library so its behavior matches exactly
// what a developer sees at the terminal — hooks, config, worktrees, and notes
// all resolve through the same git the user already trusts.
package git

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// NotesRef is the ref Warden stores provenance under. A dedicated notes ref
// keeps run records out of the commit graph so they can be pushed, fetched,
// and rewritten independently of history.
const NotesRef = "refs/notes/warden"

// AnchorRefPrefix namespaces the refs that keep attested commits reachable, so
// gc cannot prune the evidence a re-attestation would be carried from. See
// Repo.AnchorAttested.
const AnchorRefPrefix = "refs/warden/attested/"

// LocalNotesRef and LocalAnchorRefPrefix hold the note and the commit of a
// gate started by hand (ADR 0016 §1.4). warden never pushes either.
const (
	LocalNotesRef        = "refs/notes/warden-local"
	LocalAnchorRefPrefix = "refs/warden/local/"
)

// ErrBranchMoved reports that a branch advanced between the start of a run and
// the attempt to fast-forward it. It is the guard that prevents Warden from
// clobbering work another process committed mid-run.
var ErrBranchMoved = errors.New("branch moved during run")

// ErrNotARepository reports that a path is not inside a git repository. It is a
// sentinel so callers can tell "you pointed me somewhere without a repo" — a
// user-fixable situation — from a repository that exists but could not be read.
// The MCP server distinguishes the two: the first degrades to a surface that
// explains itself, the second still fails at startup.
var ErrNotARepository = errors.New("not a git repository")

// Repo is a handle to a git repository rooted at Dir.
type Repo struct {
	Dir                    string
	skipDependencyExposure bool
	// commitIndex is the copy of the index the commit being made is written
	// from, "" when the repository's own index is meant (UseCommitIndex).
	commitIndex string
	// session, while a VerifiedSession is open, is the verified view every
	// verified walk shares (#459).
	session *viewSession
	// Yields decides whether this clone's note gives way to the remote's when
	// both hold a different one for the same commit. Nil: it never does, and
	// the conflict is reported. Yielded is told about each that did, once the
	// notes are published.
	Yields  func(NoteConflict) bool
	Yielded func(NoteConflict)
}

// Open finds the repository root containing path and returns a Repo. Resolving
// to the top level up front means every later command runs from a stable
// working directory regardless of where the caller invoked Warden.
func Open(path string) (*Repo, error) {
	// Bootstrap: run from the requested path, not r.Dir, since we don't have a
	// root yet.
	cmd := exec.Command("git", "-C", path, "rev-parse", "--show-toplevel")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git: %s is not a repository: %w: %v: %s", path, ErrNotARepository, err, strings.TrimSpace(stderr.String()))
	}
	return &Repo{Dir: strings.TrimSpace(stdout.String())}, nil
}

// gitCmd builds a git command rooted at dir. It centralizes construction so
// callers that need to stream stdin (e.g. git apply) share the same setup as
// run.
// hookEnvVars are the per-invocation git environment variables git sets for a
// hook process. Warden runs its own git subcommands (worktree add, diff, push)
// from inside those hooks; if they inherit these, git operates against the
// hook's temp index/dir instead of the repo — e.g. `git worktree add` fails
// with "index file open failed". Scrubbing them makes Warden's git behave as if
// run fresh at the terminal, which is the whole point of shelling out to git.
var hookEnvVars = []string{
	"GIT_INDEX_FILE",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_PREFIX",
	"GIT_OBJECT_DIRECTORY",
	"GIT_COMMON_DIR",
	"GIT_INDEX_VERSION",
}

func gitCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = ScrubHookEnv(os.Environ())
	if err := refusedReadOnly(args); err != nil {
		cmd.Err = err // Start fails with it
	}
	return cmd
}

// ScrubHookEnv removes the git hook environment variables (GIT_INDEX_FILE,
// GIT_DIR, …) that git exports when running a pre-commit/pre-push hook. A step
// (or warden's own git subcommands) must not inherit them: they point at the
// live repo's index/gitdir, so a git-aware tool run inside the disposable
// worktree — golangci-lint's new-from-rev, git diff — would otherwise resolve
// against the hook's index instead of the worktree and misbehave.
func ScrubHookEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !isHookEnvVar(kv) {
			out = append(out, kv)
		}
	}
	return out
}

func isHookEnvVar(kv string) bool {
	for _, k := range hookEnvVars {
		if strings.HasPrefix(kv, k+"=") {
			return true
		}
	}
	return false
}

// run executes git with args in r.Dir and returns trimmed stdout. On failure it
// folds stderr into the error so callers get git's own diagnostic, not just an
// opaque exit code.
func (r *Repo) run(args ...string) (string, error) {
	return runIn(r.Dir, args...)
}

// NamedTree is the tree that name names: a tree id, or anything with a tree,
// such as a commit.
func (r *Repo) NamedTree(name string) (string, error) {
	return r.runObjects("rev-parse", "--verify", "-q", "--end-of-options", name+"^{tree}")
}

// missingObjects says which of commit's own tree and files the repository at
// dir cannot read: nil when it has them all.
func missingObjects(dir, commit string) error {
	out, err := runIn(dir, "rev-list", "--objects", "--missing=print", "--no-walk", commit)
	if err != nil {
		return err
	}
	var missing []string
	for _, line := range splitLines(out) {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	first := "object " + missing[0]
	// Without every tree there is no listing, and the id is what there is.
	if list, err := runIn(dir, "ls-tree", "-r", commit); err == nil {
		for _, line := range splitLines(list) {
			if meta, path, ok := strings.Cut(line, "\t"); ok && strings.HasSuffix(meta, missing[0]) {
				first = path
			}
		}
	}
	return fmt.Errorf("git: %d object(s) of %s are not in this clone, the first %s", len(missing), commit, first)
}

// ScratchCheckout is a checkout of commit in a repository of its own, outside
// this one: it borrows this one's objects and writes nothing into it, not even
// a worktree entry. remove deletes it.
func (r *Repo) ScratchCheckout(commit string) (dir string, remove func(), err error) {
	tmp, err := os.MkdirTemp("", "warden-checkout-*")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.RemoveAll(tmp) }
	dir = filepath.Join(tmp, "checkout")
	if _, err := r.run("clone", "-q", "--shared", "--no-checkout", r.Dir, dir); err != nil {
		remove()
		return "", nil, err
	}
	// A shallow clone is not borrowed from: git copies what its branches and
	// tags reach, which need not include commit. Ask for it by its id.
	if _, err := runIn(dir, "cat-file", "-e", commit+"^{commit}"); err != nil {
		if _, err := runIn(dir, "-c", "protocol.version=2", "fetch", "-q", "--no-tags", "--update-shallow",
			"--upload-pack=git -c uploadpack.allowAnySHA1InWant=true upload-pack", "origin", commit); err != nil {
			remove()
			return "", nil, err
		}
	}
	// Looked for before the checkout, which can end with success without a
	// file. Whether the result reads as changed says nothing: paths that differ
	// only in case, or line endings, do that to a complete checkout.
	if err := missingObjects(dir, commit); err != nil {
		remove()
		return "", nil, err
	}
	if _, err := runIn(dir, "-c", "core.hooksPath="+os.DevNull, "checkout", "-q", "--detach", commit); err != nil {
		remove()
		return "", nil, err
	}
	return dir, remove, nil
}

// noReplace is git's global option that reads every object as it is, not
// as a replace ref (refs/replace/*) would show it. A read that a proof's
// trust rests on (a commit's tree, its parents, the anchor's line) must see
// the commits themselves: a replace ref is local configuration a fetch can
// bring in, not history.
const noReplace = "--no-replace-objects"

// noGrafts points git's graft file at the null device. Grafts
// (<gitdir>/info/grafts) rewrite a commit's parents just as a replace ref
// does, and --no-replace-objects leaves them in effect.
var noGrafts = "GIT_GRAFT_FILE=" + os.DevNull

// objectsCmd is gitCmd for a read that must see objects as they are: no
// replace refs and no grafts.
func objectsCmd(dir string, args ...string) *exec.Cmd {
	cmd := gitCmd(dir, append([]string{noReplace}, args...)...)
	cmd.Env = append(cmd.Env, noGrafts)
	return cmd
}

// runObjects is run through objectsCmd.
func (r *Repo) runObjects(args ...string) (string, error) {
	out, err := runCmd(objectsCmd(r.Dir, args...), args)
	return strings.TrimSpace(out), err
}

// runIn executes git with args in dir and returns trimmed stdout. It backs both
// Repo.run and worktree operations that must target a worktree directory rather
// than the repo root.
func runIn(dir string, args ...string) (string, error) {
	out, err := runRawIn(dir, args...)
	return strings.TrimSpace(out), err
}

// runRawIn is runIn without trimming. Diffs and patches must be applied
// byte-for-byte — trimming can strip a hunk's trailing blank context lines,
// corrupting the patch's line counts — so diff/patch capture uses this.
func runRawIn(dir string, args ...string) (string, error) {
	return runCmd(gitCmd(dir, args...), args)
}

// runCmd runs cmd, a git invocation with args, and returns its raw stdout.
func runCmd(cmd *exec.Cmd, args []string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// runAtMost is run for a command whose output somebody else decides: more than
// limit bytes is an error, and git is stopped.
func (r *Repo) runAtMost(limit int64, args ...string) (string, error) {
	cmd := gitCmd(r.Dir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	tooMuch := int64(len(out)) > limit
	if tooMuch || readErr != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	switch {
	case tooMuch:
		return "", fmt.Errorf("git %s: more than %d bytes of output", strings.Join(args, " "), limit)
	case readErr != nil:
		return "", readErr
	case err != nil:
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// ResolveSHA resolves a ref (branch, tag, HEAD, short sha) to a full commit SHA.
func (r *Repo) ResolveSHA(ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	return r.run("rev-parse", ref)
}

// CurrentBranch returns the checked-out branch name (or "HEAD" when detached).
//
// A branch with no commits yet — a fresh `git init`, or `git switch --orphan` —
// has a name and no commit, so `rev-parse --abbrev-ref HEAD` fails on it with
// "ambiguous argument 'HEAD'". The name is still what HEAD points at, and the
// first commit on a branch is gated under that name like any other.
func (r *Repo) CurrentBranch() (string, error) {
	branch, err := r.run("rev-parse", "--abbrev-ref", "HEAD")
	if err == nil {
		return branch, nil
	}
	if unborn, uerr := r.unbornBranch(); uerr == nil && unborn != "" {
		return unborn, nil
	}
	return "", err
}

// Unborn reports whether HEAD names a branch that has no commit yet.
func (r *Repo) Unborn() (bool, error) {
	branch, err := r.unbornBranch()
	return branch != "", err
}

// unbornBranch returns the branch HEAD names when that branch has no commit,
// and "" when HEAD resolves (or is detached). Both probes are needed: HEAD
// failing to resolve alone also describes a corrupt repository, which must not
// be mistaken for an empty one.
func (r *Repo) unbornBranch() (string, error) {
	if _, err := r.run("rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		return "", nil
	}
	branch, err := r.run("symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git: HEAD names neither a commit nor a branch: %w", err)
	}
	return branch, nil
}

// HasCommits reports whether the repository holds any commit on any ref. It
// separates an empty repository from an orphan branch in one with history:
// HEAD is unborn in both, and only the first has nothing to predate.
func (r *Repo) HasCommits() (bool, error) {
	out, err := r.run("rev-list", "--all", "--max-count=1")
	if err != nil {
		return false, err
	}
	return out != "", nil
}

// emptyBaseCommit returns a parentless commit of the empty tree, the stand-in
// for HEAD on a branch that has no commit yet. `git worktree add` needs a
// commit to check out, and `git diff --cached` on such a branch is already a
// diff against the empty tree, so the staged change applies on top of it
// exactly as it would on a real parent.
//
// Identity and dates are fixed so the object is the same every run: one
// unreferenced commit in the object store, not one per attempt. It is never
// pointed at by a ref, so `git gc` collects it once nothing uses it.
func (r *Repo) emptyBaseCommit() (string, error) {
	tree, err := r.EmptyTree()
	if err != nil {
		return "", err
	}
	const epoch = "1970-01-01T00:00:00+0000"
	cmd := gitCmd(r.Dir, "commit-tree", tree, "-m", "warden: empty base for a first commit")
	cmd.Env = append(cmd.Env,
		"GIT_AUTHOR_NAME=warden", "GIT_AUTHOR_EMAIL=warden", "GIT_AUTHOR_DATE="+epoch,
		"GIT_COMMITTER_NAME=warden", "GIT_COMMITTER_EMAIL=warden", "GIT_COMMITTER_DATE="+epoch,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git commit-tree (empty base): %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// HeadSHA returns the full SHA of HEAD.
func (r *Repo) HeadSHA() (string, error) {
	return r.run("rev-parse", "HEAD")
}

// ConfigValue reads a git config value, or "" when it is unset. An unset key is
// an ordinary state, not an error — callers use this to pick up a setting the
// developer already made (user.signingkey) and fall back when they have not.
func (r *Repo) ConfigValue(key string) string {
	v, err := r.run("config", "--get", key)
	if err != nil {
		return ""
	}
	return v
}

// LocalConfigValue is ConfigValue read from the clone's own config file alone,
// not from the user's or the machine's, nor from a file it includes.
func (r *Repo) LocalConfigValue(key string) string {
	v, err := r.run("config", "--local", "--no-includes", "--get", key)
	if err != nil {
		return ""
	}
	return v
}

// CommonDir is the git directory all worktrees of the clone share.
func (r *Repo) CommonDir() (string, error) {
	return r.run("rev-parse", "--path-format=absolute", "--git-common-dir")
}

// RemoteURL returns the configured URL for remote, or "" when that remote does
// not exist. A repo with no remote is an ordinary state — a local-only checkout
// — not an error, so a caller that only wants to NAME the repository can treat
// the miss as "unknown" and fall back to a bare identifier.
func (r *Repo) RemoteURL(remote string) string {
	return r.ConfigValue("remote." + remote + ".url")
}

// RefsPointingAt returns the fully-qualified refs that point at sha right now:
// local branches, tags, and remote-tracking branches, sorted and deduplicated.
//
// "Right now" is the point. SLSA's VSA asks for the references that pointed at a
// revision WHEN THE ATTESTATION WAS CREATED, which is a fact about this
// repository at this moment — not about the gated run, which may have happened
// on a different ref, and not about the upstream repository, which this checkout
// cannot see. A caller must not read `refs/heads/main` here as proof the commit
// is on main upstream: a local branch name is chosen by whoever holds the
// checkout. It narrows what a consumer must consider; it does not settle it.
//
// A commit with no refs pointing at it is ordinary — it is what every commit in
// the middle of a branch looks like — so an empty result is not an error, and
// the caller omits the annotation rather than emitting an empty list.
func (r *Repo) RefsPointingAt(sha string) ([]string, error) {
	if sha == "" {
		return nil, nil
	}
	out, err := r.run("for-each-ref", "--points-at", sha, "--format=%(refname)",
		"refs/heads", "refs/tags", "refs/remotes")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var refs []string
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || seen[ln] {
			continue
		}
		seen[ln] = true
		refs = append(refs, ln)
	}
	sort.Strings(refs)
	return refs, nil
}

// MergeBase returns the best common ancestor of HEAD and ref (e.g.
// "origin/main"), the anchor Warden diffs against to scope a change.
func (r *Repo) MergeBase(ref string) (string, error) {
	return r.run("merge-base", "HEAD", ref)
}

// DiffStats computes files touched, lines changed, and touched paths for the
// range base..HEAD. It parses --numstat so additions and deletions are summed
// exactly as git counts them.
//
// An empty base is an ERROR, not a mode. It used to select
// `git diff --cached --numstat` — the staged index — which made "" mean two
// incompatible things at a single call site: the caller that could not resolve
// a base passed "" to say so, and got the index measured instead. At pre-push
// the index is empty, because everything is already committed. So the run saw
// zero files touched, no path rule could match, and risk read as low at any
// size — silently, behind a passing gate.
//
// Nothing legitimately wants the index through here: StagedPaths is that, and
// is what StagedDiffStats calls. So the mode is removed rather than repaired,
// and a caller without a base must now say which base it means.
func (r *Repo) DiffStats(base string) (domain.DiffStats, error) {
	if base == "" {
		return domain.DiffStats{}, errors.New("diff stats: empty base; pass a ref, or use StagedPaths for the index")
	}
	out, err := runRawIn(r.Dir, changedPathsArgs("--numstat", base+"..HEAD")...)
	if err != nil {
		return domain.DiffStats{}, err
	}
	return parseNumstatZ(out), nil
}

// DiffStatsBetween reads an explicit immutable comparison, independent of HEAD
// and the working directory. Both endpoints must be full object identities.
func (r *Repo) DiffStatsBetween(base, commit string) (domain.DiffStats, error) {
	if !domain.ValidTreeSHA(base) || !domain.ValidTreeSHA(commit) {
		return domain.DiffStats{}, errors.New("diff stats: full object identities required")
	}
	args := changedPathsArgs("--numstat", base+".."+commit)
	out, err := runCmd(objectsCmd(r.Dir, args...), args)
	if err != nil {
		return domain.DiffStats{}, err
	}
	return parseNumstatZ(out), nil
}

// changedPathsArgs builds a `git diff` invocation whose path column is the
// real repository path, for every caller that derives a set of changed paths.
//
// git's defaults do not give one. With rename detection on (the default since
// 2.9) a moved file is reported once, as `old/{a => b}/f` in --numstat or as
// only its new name in --name-only; and with core.quotePath (also default) a
// path with non-ASCII bytes, quotes or control characters is C-quoted. Neither
// string is a path, so a `match.paths` glob or a step reading
// WARDEN_CHANGED_FILES missed the file — a rename out of a guarded directory
// left no trace of that directory in the change set at all.
//
// -z turns quoting off and NUL-terminates each record; --no-renames reports a
// rename as the deletion of the old path and the addition of the new one, so
// both directories are in the set. --no-ext-diff and --no-textconv keep a
// user's diff drivers out of a machine-read listing.
func changedPathsArgs(format string, rest ...string) []string {
	args := []string{"diff", format, "-z", "--no-renames", "--no-ext-diff", "--no-textconv"}
	return append(args, rest...)
}

// ChangedPaths returns the paths that differ between the trees of from and to
// (commits or trees), with the same real-path guarantees as every other
// changed-path listing: a rename is its old and its new path, and no path is
// quoted. Workspace selection attributes each one to a workspace, so a path
// in any other form would be owned by nothing.
func (r *Repo) ChangedPaths(from, to string) ([]string, error) {
	if from == "" || to == "" {
		return nil, errors.New("changed paths: both revisions are required")
	}
	if strings.HasPrefix(from, "-") || strings.HasPrefix(to, "-") {
		return nil, fmt.Errorf("changed paths: %q/%q: a revision cannot start with '-'", from, to)
	}
	out, err := runRawIn(r.Dir, changedPathsArgs("--name-only", from, to, "--")...)
	if err != nil {
		return nil, err
	}
	return splitNUL(out), nil
}

// DefaultBranchRef is the remote's default head, e.g. "origin/main". It names
// the point a branch integrates INTO, which is the only sensible diff base for
// a branch that has no upstream of its own yet.
func (r *Repo) DefaultBranchRef(remote string) (string, error) {
	return r.run("rev-parse", "--abbrev-ref", remote+"/HEAD")
}

// EmptyTree is this repository's empty-tree object — the base that makes
// `base..HEAD` mean "everything on this branch". Computed rather than
// hard-coded, because the well-known 4b825dc… is the SHA-1 value and a
// sha256-format repository has a different one.
func (r *Repo) EmptyTree() (string, error) {
	return r.run("hash-object", "-t", "tree", os.DevNull)
}

// StagedPaths returns the paths with staged changes. It reports the same
// DiffStats shape as DiffStats but only fills Paths and FilesTouched, since the
// caller needs the path set, not line counts.
func (r *Repo) StagedPaths() (domain.DiffStats, error) {
	out, err := r.runStaged(changedPathsArgs("--name-only", "--cached")...)
	if err != nil {
		return domain.DiffStats{}, err
	}
	paths := splitNUL(out)
	return domain.DiffStats{FilesTouched: len(paths), Paths: paths}, nil
}

// parseNumstatZ turns `git diff --numstat -z` output into DiffStats. Each
// record is "added<TAB>deleted<TAB>path<NUL>", and the path is raw bytes —
// never quoted, never trimmed, so a tab or trailing space in a name survives.
// Binary files report "-" for both counts; they count toward files touched but
// not lines.
//
// A rename record has an empty path column followed by two more NUL-terminated
// fields, the old path and the new. changedPathsArgs passes --no-renames so git
// does not emit one, but if it ever does, both paths are reported: dropping
// either would hide a directory the change touched.
func parseNumstatZ(out string) domain.DiffStats {
	var stats domain.DiffStats
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		cols := strings.SplitN(fields[i], "\t", 3)
		if len(cols) < 3 {
			continue
		}
		paths := []string{cols[2]}
		if cols[2] == "" {
			if i+2 >= len(fields) {
				break
			}
			paths = []string{fields[i+1], fields[i+2]}
			i += 2
		}
		for _, p := range paths {
			if p != "" {
				stats.FilesTouched++
				stats.Paths = append(stats.Paths, p)
			}
		}
		if added, err := strconv.Atoi(cols[0]); err == nil {
			stats.LinesChanged += added
		}
		if deleted, err := strconv.Atoi(cols[1]); err == nil {
			stats.LinesChanged += deleted
		}
	}
	return stats
}

// splitNUL splits NUL-terminated git output into its fields, dropping empty
// ones, so empty output yields a nil slice.
func splitNUL(s string) []string {
	var out []string
	for _, f := range strings.Split(s, "\x00") {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// splitLines splits on newlines and drops empty entries so empty git output
// yields a nil slice rather than a phantom one-element slice.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// MergeBaseOf is the best common ancestor of two revisions, for a caller that
// asks about a commit other than HEAD (MergeBase is HEAD-relative).
func (r *Repo) MergeBaseOf(a, b string) (string, error) {
	return r.run("merge-base", a, b)
}

// TreesOf maps each commit to its tree, every commit read hash-verified
// through one `cat-file --batch` (warden#456): a tree-keyed proof is lent on
// this answer, so a candidate's tree is named by its own verified bytes. A
// commit that no longer exists, or an id that names no commit, is left out
// of the map; an object whose bytes do not hash to its id is an error.
func (r *Repo) TreesOf(commits []string) (map[string]string, error) {
	out := make(map[string]string, len(commits))
	if len(commits) == 0 {
		return out, nil
	}
	o, err := r.openObjects()
	if err != nil {
		return nil, err
	}
	defer func() { _ = o.Close() }()
	for _, c := range commits {
		if !IsObjectID(c) {
			continue
		}
		_, content, err := o.peelCommit(c)
		var mismatch *HashMismatchError
		switch {
		case errors.As(err, &mismatch):
			return nil, err
		case err != nil:
			continue
		}
		tree, _, err := commitHeaders(content)
		if err != nil {
			return nil, err
		}
		out[c] = tree
	}
	return out, nil
}

// VerifiedMergeBaseOf is MergeBaseOf over verified objects only
// (warden#456): both histories are read hash-verified into a private
// repository and git computes the merge base there. A verify computes the
// fingerprint a lent proof must match from it; the gate itself keeps
// MergeBaseOf.
//
// "No merge base" is ("", nil), and only for the two cases a gate falls
// back from: a revision that does not resolve (a branch not yet on the
// remote) and two histories with no common ancestor, the latter only when
// the walk met no shallow boundary (a shallow clone, or a planted
// .git/shallow, cuts the history short: refusing costs a shallow clone
// reuse, never a proof). Anything else (an
// object missing from the history, bytes that do not hash to their id, git
// failing in the view) is an error, so a caller never falls back to another
// base because a walk could not be trusted.
func (r *Repo) VerifiedMergeBaseOf(a, b string) (base string, err error) {
	err = r.inVerifiedView(func(v *verifiedView) error {
		base, err = mergeBaseIn(v, a, b)
		return err
	})
	return base, err
}

// VerifiedIsAncestor reports whether a is b or one of b's ancestors, over
// verified objects only (#501): a retired key's bound, judged for a lent
// proof, is read from the same hash-verified history the proof is. A commit
// this clone does not have is an error, never false, so a caller cannot
// mistake a bound it could not check for one that does not reach.
func (r *Repo) VerifiedIsAncestor(a, b string) (within bool, err error) {
	err = r.inVerifiedView(func(v *verifiedView) error {
		ao, found, err := v.commitTip(a)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("git: %s is not a commit in this repository", a)
		}
		bo, found, err := v.commitTip(b)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("git: %s is not a commit in this repository", b)
		}
		base, err := mergeBaseIn(v, ao, bo)
		if err != nil {
			return err
		}
		within = base == ao
		return nil
	})
	return within, err
}

func mergeBaseIn(v *verifiedView, a, b string) (string, error) {
	ao, found, err := v.commitTip(a)
	if err != nil || !found {
		return "", err
	}
	bo, found, err := v.commitTip(b)
	if err != nil || !found {
		return "", err
	}
	if err := v.addCommits(ao, bo); err != nil {
		return "", err
	}
	base, err := v.git("merge-base", ao, bo)
	if exitedWithOne(err) && base == "" {
		cut, err := v.reachesShallow(ao, bo)
		if err != nil {
			return "", err
		}
		if cut {
			// The walk stopped at a shallow boundary: the common history
			// may lie behind it. A shallow file names its boundary, and a
			// planted one would choose the gate's fallback base.
			return "", fmt.Errorf("git: no merge base of %s and %s within this repository's shallow history: the history is cut short, so it is not the gate's no-common-ancestor case", ao, bo)
		}
		return "", nil // no common ancestor
	}
	return base, err
}

// VerifiedDiffStatsBetween is DiffStatsBetween over verified objects only
// (warden#456): the two commits (or trees), and every tree and blob that
// differs between them, are read hash-verified into a private repository and
// git diffs them there.
func (r *Repo) VerifiedDiffStatsBetween(base, commit string) (domain.DiffStats, error) {
	if !domain.ValidTreeSHA(base) || !domain.ValidTreeSHA(commit) {
		return domain.DiffStats{}, errors.New("diff stats: full object identities required")
	}
	var stats domain.DiffStats
	err := r.inVerifiedView(func(v *verifiedView) (err error) {
		stats, err = diffStatsIn(v, base, commit)
		return err
	})
	return stats, err
}

func diffStatsIn(v *verifiedView, base, commit string) (domain.DiffStats, error) {
	baseTree, err := v.rootTree(base)
	if err != nil {
		return domain.DiffStats{}, err
	}
	tree, err := v.rootTree(commit)
	if err != nil {
		return domain.DiffStats{}, err
	}
	if err := v.addTreeDiff(baseTree, tree); err != nil {
		return domain.DiffStats{}, err
	}
	args := changedPathsArgs("--numstat", base+".."+commit)
	out, err := runCmd(v.cmd(args...), args)
	if err != nil {
		return domain.DiffStats{}, err
	}
	return parseNumstatZ(out), nil
}
