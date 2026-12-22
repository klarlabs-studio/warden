package git

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// history is a repository with the shapes the verified reads must answer
// exactly as git does: a base with .warden.yaml and a subdirectory, a main
// line, a feature branch with a rename, a merge, and an annotated tag.
type history struct {
	r                       *Repo
	base, main1, feat, merg string
}

func newHistory(t *testing.T, format string) *history {
	t.Helper()
	r := newObjectRepo(t, format)
	dir := r.Dir
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) string {
		t.Helper()
		gitRun(t, dir, "add", "-A")
		gitRun(t, dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "commit", "-q", "--no-verify", "-m", msg)
		return strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	}
	gitRun(t, dir, "checkout", "-q", "-b", "main")
	write(".warden.yaml", "steps:\n  pre_push: [test]\n")
	write("d/a.txt", "one\ntwo\n")
	write("d/e/b.txt", "deep\n")
	h := &history{r: r}
	h.base = commit("base")
	write("m.txt", "main\n")
	h.main1 = commit("main 1")
	gitRun(t, dir, "checkout", "-q", "-b", "feature", h.base)
	gitRun(t, dir, "mv", "d/a.txt", "d/renamed.txt")
	write("d/e/b.txt", "deeper\nstill\n")
	write(".warden.yaml", "steps:\n  pre_push: [test, lint]\n")
	h.feat = commit("feature")
	gitRun(t, dir, "checkout", "-q", "main")
	gitRun(t, dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "merge", "-q", "--no-ff", "-m", "merge", "feature")
	h.merg = strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	gitRun(t, dir, "-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "tag", "-a", "-m", "v1", "v1", h.merg)
	return h
}

// The verified reads answer exactly as git does on an intact repository: a
// verify's fingerprint must equal the one the gate computed with git.
func TestVerifiedReads_AgreeWithGitOnAnIntactRepository(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			h := newHistory(t, format)
			r := h.r
			for _, c := range []string{h.base, h.main1, h.feat, h.merg, "v1", "HEAD"} {
				tree, err := r.TreeSHA(c)
				if want := strings.TrimSpace(mustGit(t, r.Dir, "rev-parse", c+"^{tree}")); err != nil || tree != want {
					t.Errorf("TreeSHA(%s) = %q, %v; git says %s", c, tree, err, want)
				}
				parents, err := r.ParentsOf(c)
				want := strings.Fields(mustGit(t, r.Dir, "rev-list", "--parents", "-n", "1", c+"^{commit}"))[1:]
				if err != nil || !slices.Equal(parents, want) {
					t.Errorf("ParentsOf(%s) = %v, %v; git says %v", c, parents, err, want)
				}
				for _, path := range []string{".warden.yaml", "d/e/b.txt", "d/renamed.txt", "d/a.txt", "missing", "d", "d/missing/x"} {
					data, found, err := r.FileAtRef(c, path)
					wantData, gitErr := gitCmd(r.Dir, "show", c+":"+path).Output()
					gitFound := gitErr == nil && !strings.HasPrefix(string(wantData), "tree ")
					if path == "d" {
						// A directory is no file: git lists it, warden refuses it.
						if err == nil || found {
							t.Errorf("FileAtRef(%s, d) = found %v, %v; want an error", c, found, err)
						}
						continue
					}
					if err != nil || found != gitFound || (found && string(data) != string(wantData)) {
						t.Errorf("FileAtRef(%s, %s) = %q, %v, %v; git says %q, %v", c, path, data, found, err, wantData, gitFound)
					}
				}
			}
			trees, err := r.TreesOf([]string{h.base, h.feat, h.merg, strings.Repeat("0", len(h.base))})
			if err != nil || len(trees) != 3 || trees[h.feat] != strings.TrimSpace(mustGit(t, r.Dir, "rev-parse", h.feat+"^{tree}")) {
				t.Errorf("TreesOf = %v, %v", trees, err)
			}
			for _, pair := range [][2]string{{h.feat, h.main1}, {h.merg, h.base}, {h.feat, "main"}} {
				got, err := r.VerifiedMergeBaseOf(pair[0], pair[1])
				want, _ := r.MergeBaseOf(pair[0], pair[1])
				if err != nil || got != want {
					t.Errorf("VerifiedMergeBaseOf(%s, %s) = %q, %v; git says %q", pair[0], pair[1], got, err, want)
				}
			}
			// #501: ancestry over verified objects agrees with git's, both
			// ways, including a commit with itself.
			for _, pair := range [][2]string{{h.base, h.feat}, {h.feat, h.base}, {h.feat, h.merg}, {h.main1, h.feat}, {h.merg, h.merg}} {
				got, err := r.VerifiedIsAncestor(pair[0], pair[1])
				want, _ := r.IsAncestor(pair[0], pair[1])
				if err != nil || got != want {
					t.Errorf("VerifiedIsAncestor(%s, %s) = %v, %v; git says %v", pair[0], pair[1], got, err, want)
				}
			}
			if _, err := r.VerifiedIsAncestor(h.base, strings.Repeat("e", len(h.base))); err == nil {
				t.Error("VerifiedIsAncestor with a commit this clone does not have must be an error, not false")
			}
			empty, err := r.EmptyTree()
			if err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2]string{{h.base, h.feat}, {h.base, h.merg}, {empty, h.feat}, {h.main1, h.feat}} {
				got, err := r.VerifiedDiffStatsBetween(pair[0], pair[1])
				want, _ := r.DiffStatsBetween(pair[0], pair[1])
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("VerifiedDiffStatsBetween(%s, %s) = %+v, %v; git says %+v", pair[0][:8], pair[1][:8], got, err, want)
				}
			}
			for _, pair := range [][2]string{{h.feat, h.merg}, {h.main1, h.merg}, {h.merg, h.main1}, {h.base, h.merg}} {
				fork, found, err := r.MainlineFork(pair[0], pair[1])
				wantFork, wantFound, _ := unverifiedMainlineFork(r, pair[0], pair[1])
				if err != nil || fork != wantFork || found != wantFound {
					t.Errorf("MainlineFork(%s, %s) = %q %v, %v; git says %q %v", pair[0][:8], pair[1][:8], fork, found, err, wantFork, wantFound)
				}
			}
		})
	}
}

// unverifiedMainlineFork is the walk on the clone itself, as before #456.
func unverifiedMainlineFork(r *Repo, commit, mainline string) (string, bool, error) {
	return mainlineFork(r.runObjects, commit, mainline)
}

// A shallow clone's walks stop where its history does, verified or not.
func TestVerifiedReads_ShallowClone(t *testing.T) {
	h := newHistory(t, "sha1")
	dir := filepath.Join(t.TempDir(), "shallow")
	gitRun(t, t.TempDir(), "clone", "-q", "--depth", "2", "--branch", "main", "file://"+h.r.Dir, dir)
	r := &Repo{Dir: dir}
	head := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	parent := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD^1"))
	got, err := r.VerifiedMergeBaseOf(head, parent)
	if want, _ := r.MergeBaseOf(head, parent); err != nil || got != want {
		t.Errorf("VerifiedMergeBaseOf = %q, %v; git says %q", got, err, want)
	}
	fork, found, err := r.MainlineFork(parent, head)
	wantFork, wantFound, _ := unverifiedMainlineFork(r, parent, head)
	if err != nil || fork != wantFork || found != wantFound {
		t.Errorf("MainlineFork = %q %v, %v; git says %q %v", fork, found, err, wantFork, wantFound)
	}
}

// swap makes victim read as source's bytes: by its loose file, or through a
// forged pack index with victim's loose file gone.
type swap func(t *testing.T, r *Repo, format, victim, source string)

var swaps = map[string]swap{
	"loose": func(t *testing.T, r *Repo, _ string, victim, source string) {
		t.Helper()
		plantLoose(t, r.Dir, victim, source)
	},
	"packed": func(t *testing.T, r *Repo, format, victim, source string) {
		t.Helper()
		if err := os.Remove(loosePath(r.Dir, victim)); err != nil {
			t.Fatal(err)
		}
		forgePack(t, r.Dir, format, victim, source)
	},
}

// wantMismatch asserts err names victim's bytes as not hashing to its id.
func wantMismatch(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "does not hash to its id") {
		t.Errorf("%s: want the forged object refused, got %v", what, err)
	}
}

// warden#456: each read a tree-keyed or equivalent verify rests on refuses
// an object whose bytes are another object's, loose or packed, where git
// itself serves the other object's bytes (show, rev-list, merge-base, diff)
// or answers from a peel (rev-parse, cat-file --batch-check).
func TestVerifiedReads_RefuseAnObjectWhoseBytesAreAnotherObject(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		for how, plant := range swaps {
			t.Run(format+"/"+how, func(t *testing.T) {
				t.Setenv("GIT_NO_REPLACE_OBJECTS", "1")

				// The feature commit reads as main1's bytes.
				h := newHistory(t, format)
				plant(t, h.r, format, h.feat, h.main1)
				if _, err := h.r.TreeSHA(h.feat); true {
					wantMismatch(t, "TreeSHA", err)
				}
				_, err := h.r.TreesOf([]string{h.feat})
				wantMismatch(t, "TreesOf", err)
				_, err = h.r.ParentsOf(h.feat)
				wantMismatch(t, "ParentsOf", err)
				_, _, err = h.r.FileAtRef(h.feat, ".warden.yaml")
				wantMismatch(t, "FileAtRef through a forged commit", err)
				_, err = h.r.VerifiedMergeBaseOf(h.merg, h.main1)
				wantMismatch(t, "VerifiedMergeBaseOf over a forged commit in the history", err)
				_, _, err = h.r.MainlineFork(h.feat, h.merg)
				wantMismatch(t, "MainlineFork over a forged commit", err)
				_, _, err = h.r.CommitAt(h.feat)
				wantMismatch(t, "CommitAt of a forged commit", err)

				// The feature's tree reads as main1's tree.
				h = newHistory(t, format)
				featTree := strings.TrimSpace(mustGit(t, h.r.Dir, "rev-parse", h.feat+"^{tree}"))
				mainTree := strings.TrimSpace(mustGit(t, h.r.Dir, "rev-parse", h.main1+"^{tree}"))
				plant(t, h.r, format, featTree, mainTree)
				_, _, err = h.r.FileAtRef(h.feat, ".warden.yaml")
				wantMismatch(t, "FileAtRef through a forged tree", err)
				_, err = h.r.VerifiedDiffStatsBetween(h.base, h.feat)
				wantMismatch(t, "VerifiedDiffStatsBetween over a forged tree", err)

				// The feature's .warden.yaml reads as base's.
				h = newHistory(t, format)
				featCfg := strings.TrimSpace(mustGit(t, h.r.Dir, "rev-parse", h.feat+":.warden.yaml"))
				baseCfg := strings.TrimSpace(mustGit(t, h.r.Dir, "rev-parse", h.base+":.warden.yaml"))
				plant(t, h.r, format, featCfg, baseCfg)
				if served := mustGit(t, h.r.Dir, "show", h.feat+":.warden.yaml"); !strings.Contains(served, "[test]\n") {
					t.Fatalf("the fixture is wrong: git should serve base's configuration, served %q", served)
				}
				_, _, err = h.r.FileAtRef(h.feat, ".warden.yaml")
				wantMismatch(t, "FileAtRef of a forged blob", err)
				_, err = h.r.VerifiedDiffStatsBetween(h.base, h.feat)
				wantMismatch(t, "VerifiedDiffStatsBetween over a forged blob", err)
			})
		}
	}
}

// The view must never read another store: alternates in the environment
// are dropped, so a walk sees only what warden wrote.
func TestWithoutAlternates(t *testing.T) {
	got := withoutAlternates([]string{"A=1", "GIT_ALTERNATE_OBJECT_DIRECTORIES=/elsewhere", "B=2"})
	if !slices.Equal(got, []string{"A=1", "B=2"}) {
		t.Errorf("withoutAlternates = %v", got)
	}
}

// forgeCommitGraph writes the clone's commit-graph, then rewrites one
// commit's record in it: its first parent to the commit parent, or its tree
// to tree (either may be ""). No object changes, so every object still
// hash-verifies; only git's walks, which read parents and trees from the
// graph instead of the commits, see the forgery.
func forgeCommitGraph(t *testing.T, r *Repo, format, commit, parent, tree string) {
	t.Helper()
	gitRun(t, r.Dir, "commit-graph", "write", "--reachable")
	path := filepath.Join(r.Dir, ".git", "objects", "info", "commit-graph")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	size := hashHexLen(format) / 2
	if string(b[:4]) != "CGPH" {
		t.Fatal("not a commit-graph")
	}
	chunks := map[string]int{}
	for i := 0; i <= int(b[6]); i++ {
		off := 8 + 12*i
		chunks[string(b[off:off+4])] = int(binary.BigEndian.Uint64(b[off+4 : off+12]))
	}
	oidl, cdat := chunks["OIDL"], chunks["CDAT"]
	index := map[string]int{}
	for i := 0; oidl+(i+1)*size <= cdat; i++ {
		index[hex.EncodeToString(b[oidl+i*size:oidl+(i+1)*size])] = i
	}
	at, ok := index[commit]
	if !ok {
		t.Fatalf("%s is not in the graph", commit)
	}
	rec := cdat + at*(size+16)
	if tree != "" {
		raw, err := hex.DecodeString(tree)
		if err != nil {
			t.Fatal(err)
		}
		copy(b[rec:rec+size], raw)
	}
	if parent != "" {
		p, ok := index[parent]
		if !ok {
			t.Fatalf("%s is not in the graph", parent)
		}
		binary.BigEndian.PutUint32(b[rec+size:], uint32(p))
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A forged commit-graph moves a commit's parent for git's walks, while every
// object still verifies. The verified reads take parents from the commit's
// own bytes and walk a view with no commit-graph, so they keep the truth.
// Whether a given git's walks follow the forged graph varies by version and
// platform (Apple git 2.54's merge-base does; CI's Linux git did not), so
// that is logged, not required: the verified answers are what is asserted.
func TestVerifiedReads_IgnoreAForgedCommitGraph(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			h := newHistory(t, format)
			r := h.r
			truthBase, _ := r.MergeBaseOf(h.main1, h.feat)
			truthParents := strings.Fields(mustGit(t, r.Dir, "rev-list", "--parents", "-n", "1", h.merg))[1:]
			truthFork, truthFound, _ := unverifiedMainlineFork(r, h.feat, h.main1)

			// main1's parent becomes feat: git's walks now see feat on the
			// main line and as main1's ancestor.
			forgeCommitGraph(t, r, format, h.main1, h.feat, "")
			if forged, _ := r.MergeBaseOf(h.main1, h.feat); forged == truthBase {
				t.Logf("this git's merge-base did not follow the forged graph; the verified answer is still checked")
			}
			got, err := r.VerifiedMergeBaseOf(h.main1, h.feat)
			if err != nil || got != truthBase {
				t.Errorf("VerifiedMergeBaseOf = %q, %v; the commits say %q", got, err, truthBase)
			}
			fork, found, err := r.MainlineFork(h.feat, h.main1)
			if forged, _, _ := unverifiedMainlineFork(r, h.feat, h.main1); forged == truthFork {
				t.Logf("this git's first-parent walk did not follow the forged graph; the verified answer is still checked")
			}
			if err != nil || fork != truthFork || found != truthFound {
				t.Errorf("MainlineFork = %q %v, %v; the commits say %q %v", fork, found, err, truthFork, truthFound)
			}

			// The merge's first parent becomes base in the graph.
			h = newHistory(t, format)
			r = h.r
			forgeCommitGraph(t, r, format, h.merg, h.base, "")
			if forged := strings.Fields(mustGit(t, r.Dir, "rev-list", "--parents", "-n", "1", h.merg))[1:]; slices.Equal(forged, truthParents) {
				t.Logf("this git's rev-list did not follow the forged graph; the verified answer is still checked")
			}
			parents, err := r.ParentsOf(h.merg)
			if err != nil || len(parents) != 2 || parents[0] == h.base {
				t.Errorf("ParentsOf(merge) = %v, %v; the commit names its own parents", parents, err)
			}
		})
	}
}
