package git

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/proc"
)

// Worktree is a disposable git worktree Warden validates in, isolated from the
// developer's working tree so a run never disturbs uncommitted work (§4.2).
// Remove tears it down.
type Worktree struct {
	Dir  string
	repo *Repo
}

// CreateWorktreeFromHead makes a detached worktree at HEAD with the currently
// staged changes applied on top, reproducing exactly what a pre-commit would
// produce. Seeding the index from a staged diff lets steps see the pending
// change without touching the real working tree (§4.2).
func (r *Repo) CreateWorktreeFromHead(materializeDeps bool) (*Worktree, error) {
	// Capture the staged diff (raw — a patch must be byte-exact) before creating
	// the worktree so a failure to stage leaves no orphan directory behind.
	// --binary emits full index lines + base85 hunks so a staged binary file
	// (an image, a built asset) round-trips through the apply below.
	stagedDiff, err := runRawIn(r.Dir, "diff", "--cached", "--binary")
	if err != nil {
		return nil, err
	}

	// The first commit on a branch has no HEAD to check out. Its staged diff
	// is already one against the empty tree, so an empty base reproduces it.
	base := "HEAD"
	if unborn, uerr := r.Unborn(); uerr != nil {
		return nil, uerr
	} else if unborn {
		if base, err = r.emptyBaseCommit(); err != nil {
			return nil, err
		}
	}
	wt, err := r.addDetachedWorktree(base, materializeDeps)
	if err != nil {
		return nil, err
	}

	// Empty diff (nothing staged) needs no apply; git apply on empty input
	// would error.
	if stagedDiff != "" {
		if err := wt.applyAndStage(stagedDiff); err != nil {
			_ = wt.Remove()
			return nil, err
		}
	}
	return wt, nil
}

// CreateWorktreeAtSnapshot makes a detached worktree at commit base whose
// index and files are exactly tree: a working-tree snapshot the live watcher
// computed (see the feedback package), checked out on top of the commit it
// was taken against. The snapshot's changes read as staged in the worktree,
// the same shape a pre-commit run sees, and files outside tree (ignored ones
// in the live checkout) are simply absent.
//
// Both must be object names, never revision expressions or options; the tree
// must already be in the object store.
func (r *Repo) CreateWorktreeAtSnapshot(base, tree string, materializeDeps bool) (*Worktree, error) {
	if !domain.ValidTreeSHA(base) || !domain.ValidTreeSHA(tree) {
		return nil, fmt.Errorf("git: snapshot worktree needs a base commit and a tree object name (got %q, %q)", base, tree)
	}
	wt, err := r.addDetachedWorktree(base, materializeDeps)
	if err != nil {
		return nil, err
	}
	// --reset discards the base checkout's index for tree's; -u updates the
	// files to match, removing those tree does not hold.
	if _, err := runIn(wt.Dir, "read-tree", "-u", "--reset", tree); err != nil {
		_ = wt.Remove()
		return nil, err
	}
	return wt, nil
}

// SnapshotPaths returns the paths that differ between commit base and tree,
// in the shape StagedPaths reports: a snapshot's change set for path rules
// and risk, as the staged diff is a commit's.
func (r *Repo) SnapshotPaths(base, tree string) (domain.DiffStats, error) {
	if !domain.ValidTreeSHA(base) || !domain.ValidTreeSHA(tree) {
		return domain.DiffStats{}, fmt.Errorf("git: snapshot paths need a base commit and a tree object name (got %q, %q)", base, tree)
	}
	out, err := runRawIn(r.Dir, changedPathsArgs("--name-only", base, tree)...)
	if err != nil {
		return domain.DiffStats{}, err
	}
	paths := splitNUL(out)
	return domain.DiffStats{FilesTouched: len(paths), Paths: paths}, nil
}

// CreateWorktreeFromBranch makes a detached worktree at the tip of branch, the
// clean starting point for a pre-push run where the changes are already
// committed (§4.3).
func (r *Repo) CreateWorktreeFromBranch(branch string, materializeDeps bool) (*Worktree, error) {
	return r.addDetachedWorktree(branch, materializeDeps)
}

// Clone creates an ephemeral worktree matching w's current tracked state — its
// committed HEAD plus any staged or unstaged changes — used to isolate a
// parallel-batch step so its writes stay confined and are discarded on Remove.
// It seeds a fresh detached worktree at w's HEAD and replays `git diff HEAD`
// (staged+unstaged, binary-safe) on top. Untracked files in w are not
// reproduced; parallel steps are read-mostly and don't depend on a sibling's
// untracked scratch. materializeDeps mirrors the run's dependency-exposure mode.
func (w *Worktree) Clone(materializeDeps bool) (*Worktree, error) {
	sha, err := w.HeadSHA()
	if err != nil {
		return nil, err
	}
	clone, err := w.repo.addDetachedWorktree(sha, materializeDeps)
	if err != nil {
		return nil, err
	}
	diff, err := runRawIn(w.Dir, "diff", "HEAD", "--binary")
	if err != nil {
		_ = clone.Remove()
		return nil, err
	}
	if diff != "" {
		if err := clone.applyAndStage(diff); err != nil {
			_ = clone.Remove()
			return nil, err
		}
	}
	return clone, nil
}

// addDetachedWorktree creates a temp dir and attaches a detached worktree at
// ref. Detaching avoids leaving a branch checked out in two places, which git
// forbids. materializeDeps controls how gitignored dependency dirs are exposed
// (see exposeGitignoredDeps).
func (r *Repo) addDetachedWorktree(ref string, materializeDeps bool) (*Worktree, error) {
	// Clear the registrations left by runs that were killed before their
	// deferred Remove could run. Cheap, and this is the only moment warden is
	// guaranteed to be looking at this repo's worktree list.
	r.pruneStaleWardenWorktrees()
	r.pruneScratchNotes()

	dir, err := os.MkdirTemp("", "warden-wt-")
	if err != nil {
		return nil, fmt.Errorf("git: create worktree temp dir: %w", err)
	}
	if _, err := r.run("worktree", "add", "--detach", dir, ref); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	// Record who owns it, so a later sweep can tell this run's worktree from
	// a killed one's while its directory is still on disk. Best-effort: an
	// unmarked worktree is simply one the sweep never judges by owner.
	recordWorktreeOwner(dir)
	wt := &Worktree{Dir: dir, repo: r}
	// A git worktree only contains tracked files, so gitignored dependency
	// directories (node_modules) are absent — JS/TS steps (tsc, eslint, vitest)
	// would fail with "command not found". Expose them from the live checkout so
	// those steps resolve their deps without a slow reinstall. Best-effort: a
	// repo with no node_modules exposes nothing and steps that don't need it are
	// unaffected.
	if !r.skipDependencyExposure {
		wt.exposeGitignoredDeps(materializeDeps)
	}
	return wt, nil
}

// wardenWorktreePrefix is the temp-dir prefix every disposable worktree gets.
// The sweep below keys on it so warden only ever removes its own leftovers.
const wardenWorktreePrefix = "warden-wt-"

// worktreeOwnerFile is the marker, inside a warden worktree's admin
// directory under .git/worktrees, naming the process that created it and
// the machine it ran on. Git ignores files it does not know there, and
// removes the directory with the registration.
//
// Its content is "<pid>\nmachine=<proc.MachineID>\n". Earlier releases wrote
// the host name on the second line; a repository on a volume shared between
// machines with the same name would then read the other machine's live pid
// as dead and remove its worktree. That form never matches the "machine="
// prefix, so such a marker is never judged — and an older warden reading the
// new form compares it to its host name, which it cannot equal.
const worktreeOwnerFile = "warden-owner"

// ownerMachinePrefix starts the owner marker's machine line.
const ownerMachinePrefix = "machine="

// worktreeAdminDir is the admin directory of the linked worktree at dir,
// read from its .git file ("gitdir: <path>", relative to dir when git was
// asked to write relative paths).
func worktreeAdminDir(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ".git")) //nolint:gosec // the worktree warden just created
	if err != nil {
		return "", err
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !ok || admin == "" {
		return "", fmt.Errorf("git: %s/.git is not a gitdir file", dir)
	}
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(dir, admin)
	}
	return filepath.Clean(admin), nil
}

// recordWorktreeOwner writes this process's pid and machine id into the
// worktree's owner marker.
func recordWorktreeOwner(dir string) {
	admin, err := worktreeAdminDir(dir)
	if err != nil {
		return
	}
	machine, ok := proc.MachineID()
	if !ok {
		return // an owner the sweep could not place on this machine
	}
	_ = os.WriteFile(filepath.Join(admin, worktreeOwnerFile), []byte(strconv.Itoa(os.Getpid())+"\n"+ownerMachinePrefix+machine+"\n"), 0o600)
}

// ownerGone reports whether the worktree whose admin directory is admin was
// created by a process on this machine that has since exited. Anything it
// cannot establish (no marker, an unreadable one, another machine's) is "not
// gone", as is a marker naming its machine only by host name (written by an
// older warden): a worktree is only ever removed on positive evidence its run
// is over. A recycled pid makes a dead run look alive, which keeps the worktree
// until the OS reaps its directory; it never makes a live run look dead.
func ownerGone(admin string) bool {
	raw, err := os.ReadFile(filepath.Join(admin, worktreeOwnerFile)) //nolint:gosec // path built from git's own admin dir
	if err != nil {
		return false
	}
	pidText, rest, _ := strings.Cut(string(raw), "\n")
	machine, ok := strings.CutPrefix(strings.TrimSpace(rest), ownerMachinePrefix)
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil || pid <= 0 || !ok || machine == "" {
		return false
	}
	if self, ok := proc.MachineID(); !ok || self != machine {
		return false
	}
	return pid != os.Getpid() && !proc.Alive(pid)
}

// pruneStaleWardenWorktrees drops the admin entries of warden worktrees whose
// directory is gone, and removes the worktrees of runs that were killed: those
// whose recorded owner on this machine has exited.
//
// Teardown is a deferred Remove, which does not run when the process is killed
// -- a CI timeout, a cancelled hook, a developer's Ctrl-C. The directory then
// leaks too, but it lives under os.MkdirTemp, which the OS reaps on its own
// schedule; the registration under .git/worktrees has no such janitor and
// survives indefinitely. Observed in one repo: nineteen orphans, every one
// reported by `git worktree list` as prunable, together pinning nineteen
// detached HEADs so `git gc` could not release the objects they reached.
//
// It is deliberately not `git worktree prune`. That prunes every entry whose
// directory is missing, including worktrees warden did not create -- someone
// else's, on an unmounted volume, temporarily absent rather than dead. Warden
// runs inside other people's repositories and should confine itself to its own
// litter, so this reads each entry's recorded path and skips anything without
// warden's prefix.
//
// Best-effort throughout: a repo that cannot be read here is a repo whose
// worktree list warden simply does not tidy, which is not worth failing a run
// over.
func (r *Repo) pruneStaleWardenWorktrees() {
	// --git-common-dir, not --git-dir: inside a linked worktree the latter
	// points at .git/worktrees/<name>, and the registrations live in the
	// shared parent.
	common, err := r.run("rev-parse", "--git-common-dir")
	if err != nil {
		return
	}
	common = strings.TrimSpace(common)
	if common == "" {
		return
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(r.Dir, common)
	}

	adminRoot := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(adminRoot)
	if err != nil {
		return // no linked worktrees have ever existed here
	}

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		admin := filepath.Join(adminRoot, e.Name())

		// The gitdir file records the worktree's own .git path, so its parent
		// is the worktree directory. Reading it beats deriving the path from
		// the admin dir name, which git may have disambiguated with a suffix.
		raw, err := os.ReadFile(filepath.Join(admin, "gitdir")) //nolint:gosec // path built from git's own admin dir
		if err != nil {
			continue
		}
		wtDir := filepath.Dir(strings.TrimSpace(string(raw)))
		if !strings.HasPrefix(filepath.Base(wtDir), wardenWorktreePrefix) {
			continue // not ours
		}
		if _, err := os.Stat(wtDir); err == nil {
			if !ownerGone(admin) {
				continue // still on disk: a live run, possibly a concurrent one
			}
			// A killed run's directory outlives it until the OS reaps the
			// temp dir; its owner marker says the run is over.
			_ = os.RemoveAll(wtDir)
		}

		_ = os.RemoveAll(admin)
		_ = os.RemoveAll(wtDir + "-golangci-cache")
	}
}

// depDirNames are gitignored dependency directories worth exposing to steps by
// symlinking them from the live checkout into the worktree.
var depDirNames = map[string]bool{"node_modules": true}

// exposeGitignoredDeps makes each dependency directory (see depDirNames) found
// in the live checkout available in the worktree at the same relative path. It
// never descends into an exposed dependency dir or .git, so a monorepo's nested
// node_modules (web/, apps/*/, site/) are each exposed without walking their
// contents.
//
// The live checkout's dependency dir may itself be a SYMLINK — this is the norm
// in a linked git worktree (e.g. Claude Code's .claude/worktrees/…), where
// node_modules points back at the main checkout's copy so deps aren't installed
// per worktree. Such a symlink is resolved to its real target so the deps are
// still exposed; a naive "only real directories" walk would skip it and leave
// the disposable worktree with no node_modules, failing every JS step.
//
// When materialize is true (the product default — see domain.Config.SymlinkDeps),
// the directory is copied so the deps are REAL files inside the worktree
// root, which every tool accepts — including Next.js 16 / Turbopack, which
// rejects a node_modules symlink whose real target resolves outside the
// worktree's filesystem root ("Symlink node_modules is invalid, it points out of
// the filesystem root"). Copies have independent contents, so a step cannot modify the live install. When materialize is false
// (symlink_deps: true) it instead SYMLINKS the resolved directory — fast, O(1),
// and enough for tsc/eslint/vitest and Node's own resolver, which follow it.
func (w *Worktree) exposeGitignoredDeps(materialize bool) {
	root := w.repo.Dir
	// skipDeps stops the walk descending into a real dependency dir (its contents
	// are exposed wholesale); a symlink entry is a leaf and isn't descended anyway.
	skipDeps := func(d fs.DirEntry) error {
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort; skip unreadable entries
		}
		name := d.Name()
		if name == ".git" {
			return skipDeps(d)
		}
		if !depDirNames[name] {
			return nil // descend into ordinary dirs; ordinary files are leaves
		}
		// A dependency dir by name — a real directory OR a symlink to one. Resolve
		// symlinks so a worktree that shares node_modules by symlink still works.
		src, err := filepath.EvalSymlinks(path)
		if err != nil {
			return skipDeps(d)
		}
		if info, err := os.Stat(src); err != nil || !info.IsDir() {
			return skipDeps(d)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return skipDeps(d)
		}
		target := filepath.Join(w.Dir, rel)
		if _, err := os.Lstat(target); err == nil {
			return skipDeps(d) // already present (tracked, or already exposed)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return skipDeps(d)
		}
		if materialize {
			if err := materializeTree(src, target); err != nil {
				// Best-effort: fall back to a symlink so the run still proceeds
				// rather than leaving a half-populated dependency dir behind.
				_ = os.RemoveAll(target)
				_ = os.Symlink(src, target)
			}
		} else {
			_ = os.Symlink(src, target)
		}
		return skipDeps(d)
	})
}

// materializeTree recreates the directory tree rooted at src under dst using independent
// copies for regular files. Directories are recreated and
// symlinks are preserved verbatim, so the result is a real in-root directory a
// filesystem-root-strict tool (Turbopack) accepts.
func materializeTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(out, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, out)
		case d.Type().IsRegular():
			// Independent bytes keep a step from modifying the live install.
			return copyFile(path, out)
		default:
			return nil // skip sockets/devices/pipes — never present in node_modules
		}
	})
}

// copyFile copies src to dst preserving the file mode for materializeTree.
func copyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// applyAndStage applies a unified diff to the worktree and stages it, so the
// seeded change is committable exactly as the developer staged it.
func (w *Worktree) applyAndStage(diff string) error {
	// run() trims trailing whitespace, but git apply rejects a patch whose
	// final hunk lacks a terminating newline, so restore it here.
	if !strings.HasSuffix(diff, "\n") {
		diff += "\n"
	}
	cmd := gitCmd(w.Dir, "apply", "--index", "--binary", "--whitespace=nowarn", "-")
	cmd.Stdin = strings.NewReader(diff)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git apply (seed worktree): %w: %s", err, string(out))
	}
	return nil
}

// HeadSHA is the worktree's current commit, read after steps (rebase, fix
// commits) have run so the pre-push fast-forward targets the validated tip.
func (w *Worktree) HeadSHA() (string, error) {
	return runIn(w.Dir, "rev-parse", "HEAD")
}

// DiffSince returns the worktree's unstaged modifications — exactly the edits
// an auto-fixing step made on top of the seeded (already-staged) state, so the
// pre-commit hook can re-apply just the fixes to the developer's live tree
// without re-touching what they had already staged (§4.2).
func (w *Worktree) DiffSince() (string, error) {
	// Raw — the returned patch is re-applied to the live tree byte-for-byte;
	// --binary so an auto-fix that touches a binary file re-applies cleanly.
	return runRawIn(w.Dir, "diff", "--binary")
}

// Remove detaches the worktree via git and deletes its temp dir. It uses
// --force because Warden's steps may leave build artifacts that would otherwise
// block removal.
func (w *Worktree) Remove() error {
	_, gitErr := w.repo.run("worktree", "remove", "--force", w.Dir)
	// Always attempt directory cleanup even if git already pruned the entry, so
	// a partially-created worktree never leaks disk.
	rmErr := os.RemoveAll(w.Dir)
	// The per-worktree golangci-lint cache (see steps.stepEnv) is a sibling
	// derived from the worktree dir; remove it too so runs don't leak caches.
	_ = os.RemoveAll(w.Dir + "-golangci-cache")
	if gitErr != nil {
		return gitErr
	}
	if rmErr != nil {
		return fmt.Errorf("git: remove worktree dir: %w", rmErr)
	}
	return nil
}

// TreeState captures the worktree's tracked state for the agent tree guard:
// HEAD, the tree its index would write (`git write-tree`, the Husky bridge's
// check), and a digest of the tracked files' unstaged changes. Untracked files
// take no part, so an agent may leave generated output behind. write-tree
// stores the index's tree object in the shared object database, which changes
// no ref, index or file.
func (w *Worktree) TreeState() (domain.TreeState, error) {
	head, err := runIn(w.Dir, "rev-parse", "HEAD")
	if err != nil {
		return domain.TreeState{}, err
	}
	index, err := runIn(w.Dir, "write-tree")
	if err != nil {
		return domain.TreeState{}, err
	}
	diff, err := runRawIn(w.Dir, "diff", "--binary", "--no-ext-diff", "--no-textconv")
	if err != nil {
		return domain.TreeState{}, err
	}
	sum := sha256.Sum256([]byte(diff))
	return domain.TreeState{Head: head, Index: index, Unstaged: hex.EncodeToString(sum[:])}, nil
}

// TrackedDirty compares both index and working tree with the checked commit.
func (w *Worktree) TrackedDirty() (bool, error) {
	diff, err := runRawIn(w.Dir, "diff", "HEAD", "--binary")
	return diff != "", err
}
