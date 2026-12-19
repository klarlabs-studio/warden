package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chain is main B -> M1 -> M2 and a feature commit F off B. The merge base
// of M2 and F is B.
type chain struct {
	r              *Repo
	b, m1, m2, f   string
	attackerStore  string // an object directory the attacker controls
	forgedM1Parent string // the parent the forged M1 names: F
}

// newForgedChain builds the chain, deletes M1 from the clone, and puts into
// attackerStore, under M1's id, a commit whose parent is F. A git that reads
// that store walks M2 -> "M1" -> F and answers F: a wrong merge base, with no
// error, from bytes warden never read.
func newForgedChain(t *testing.T) *chain {
	t.Helper()
	r := newObjectRepo(t, "sha1")
	commitTree := func(tree string, parents ...string) string {
		t.Helper()
		args := []string{"-c", "user.name=warden-test", "-c", "user.email=warden-test@invalid", "commit-tree", tree}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		cmd := gitCmd(r.Dir, append(args, "-m", "c")...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	empty := strings.TrimSpace(mustGit(t, r.Dir, "hash-object", "-w", "-t", "tree", os.DevNull))
	blob := writeBlob(t, r.Dir, "feature\n")
	cmd := gitCmd(r.Dir, "mktree")
	cmd.Stdin = strings.NewReader("100644 blob " + blob + "\tf.txt\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	featureTree := strings.TrimSpace(string(out))

	c := &chain{r: r}
	c.b = commitTree(empty)
	c.m1 = commitTree(empty, c.b)
	c.m2 = commitTree(empty, c.m1)
	c.f = commitTree(featureTree, c.b)
	if got, _ := r.MergeBaseOf(c.m2, c.f); got != c.b {
		t.Fatalf("the fixture is wrong: merge base %s, want B", got)
	}

	// The forged M1: a commit naming F as its parent, filed under M1's id.
	forged := commitTree(empty, c.f)
	c.attackerStore = filepath.Join(t.TempDir(), "objects")
	raw, err := os.ReadFile(loosePath(r.Dir, forged))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(c.attackerStore, c.m1[:2]), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.attackerStore, c.m1[:2], c.m1[2:]), raw, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(loosePath(r.Dir, c.m1)); err != nil {
		t.Fatal(err)
	}
	c.forgedM1Parent = c.f
	return c
}

// wantNoForgedBase asserts the verified merge base never answers F, the
// forged store's answer: an error (M1 is missing from the clone) is right,
// and so would be B.
func (c *chain) wantNoForgedBase(t *testing.T) {
	t.Helper()
	got, err := c.r.VerifiedMergeBaseOf(c.m2, c.f)
	if err == nil && got == c.forgedM1Parent {
		t.Fatalf("the view read the attacker's store: merge base F (%s), not B, with no error", got[:8])
	}
	if err == nil && got != c.b {
		t.Fatalf("merge base %s, want B or an error", got)
	}
}

// warden#457 review: git init copies its template into the view. A template
// (GIT_TEMPLATE_DIR, or init.templateDir in global config) that carries
// objects/info/alternates points the view at another object store, and git's
// walk reads it unverified.
func TestVerifiedView_IgnoresAnInitTemplate(t *testing.T) {
	for _, via := range []string{"GIT_TEMPLATE_DIR", "init.templateDir"} {
		t.Run(via, func(t *testing.T) {
			c := newForgedChain(t)
			tmpl := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmpl, "objects", "info"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tmpl, "objects", "info", "alternates"), []byte(c.attackerStore+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if via == "GIT_TEMPLATE_DIR" {
				t.Setenv("GIT_TEMPLATE_DIR", tmpl)
			} else {
				global := filepath.Join(t.TempDir(), "gitconfig")
				if err := os.WriteFile(global, []byte("[init]\n\ttemplateDir = "+tmpl+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GIT_CONFIG_GLOBAL", global)
			}
			c.wantNoForgedBase(t)
		})
	}
}

// A template can carry a commit-graph as well: forged here so main1's
// parent is feat, and removed from the clone so only the template could
// bring it into the view. The view's merge base stays the commits' own.
func TestVerifiedView_IgnoresACommitGraphInAnInitTemplate(t *testing.T) {
	h := newHistory(t, "sha1")
	truth, err := h.r.MergeBaseOf(h.main1, h.feat)
	if err != nil {
		t.Fatal(err)
	}
	forgeCommitGraph(t, h.r, "sha1", h.main1, h.feat, "")
	graph := filepath.Join(h.r.Dir, ".git", "objects", "info", "commit-graph")
	raw, err := os.ReadFile(graph)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(graph); err != nil {
		t.Fatal(err)
	}
	tmpl := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpl, "objects", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpl, "objects", "info", "commit-graph"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", tmpl)
	got, err := h.r.VerifiedMergeBaseOf(h.main1, h.feat)
	if err != nil || got != truth {
		t.Fatalf("VerifiedMergeBaseOf = %q, %v; the commits say %q", got, err, truth)
	}
}

// The environment's alternates never reach the view, end to end.
func TestVerifiedView_IgnoresAlternatesInTheEnvironment(t *testing.T) {
	c := newForgedChain(t)
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", c.attackerStore)
	c.wantNoForgedBase(t)
}

// Other GIT_* variables that would redirect the view's objects or history
// (a graft file making F M2's parent, a shallow file, another object
// directory) never reach it either.
func TestVerifiedView_IgnoresGitEnvironmentThatRedirectsObjects(t *testing.T) {
	c := newForgedChain(t)
	grafts := filepath.Join(t.TempDir(), "grafts")
	// A graft making M2's parent F: the same wrong answer by another route.
	if err := os.WriteFile(grafts, []byte(c.m2+" "+c.f+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_GRAFT_FILE", grafts)
	t.Setenv("GIT_SHALLOW_FILE", filepath.Join(t.TempDir(), "shallow"))
	t.Setenv("GIT_OBJECT_DIRECTORY", c.attackerStore)
	c.wantNoForgedBase(t)
}

// The view is created with no template at all, git's built-in one
// included: nothing in it that warden did not put there.
func TestVerifiedView_HasNoTemplateContent(t *testing.T) {
	h := newHistory(t, "sha1")
	v, err := h.r.openVerifiedView()
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	for _, name := range []string{"description", "hooks", "info"} {
		if _, err := os.Stat(filepath.Join(v.dir, name)); err == nil {
			t.Errorf("the view carries template content %q", name)
		}
	}
}

// Global configuration cannot steer the view's commands. Here a global
// attributes file marks every path binary, which turns git's --numstat line
// counts into "-": the diff a fingerprint's risk is computed from would
// change with nothing committed changing.
func TestVerifiedView_IgnoresGlobalConfiguration(t *testing.T) {
	h := newHistory(t, "sha1")
	truth, err := h.r.VerifiedDiffStatsBetween(h.base, h.feat)
	if err != nil || truth.LinesChanged == 0 {
		t.Fatalf("the fixture is wrong: %+v, %v", truth, err)
	}
	attrs := filepath.Join(t.TempDir(), "attributes")
	if err := os.WriteFile(attrs, []byte("* binary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The global config as git finds it on its own, in $HOME: the view
	// strips GIT_CONFIG_GLOBAL along with every GIT_* variable, so only the
	// view's explicit GIT_CONFIG_GLOBAL=/dev/null keeps $HOME's out.
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\tattributesFile = "+attrs+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	if steered, _ := h.r.DiffStatsBetween(h.base, h.feat); steered.LinesChanged == truth.LinesChanged {
		t.Fatalf("the fixture is wrong: the global attributes should change git's own counts")
	}
	got, err := h.r.VerifiedDiffStatsBetween(h.base, h.feat)
	if err != nil || got.LinesChanged != truth.LinesChanged || got.FilesTouched != truth.FilesTouched {
		t.Fatalf("VerifiedDiffStatsBetween under a global config = %+v, %v; want %+v", got, err, truth)
	}
}
