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

// newChain builds the chain with its history complete in the clone.
func newChain(t *testing.T) *chain {
	t.Helper()
	return buildChain(t, false)
}

// newForgedChain builds the chain, deletes M1 from the clone, and puts into
// attackerStore, under M1's id, a commit whose parent is F. A git that reads
// that store walks M2 -> "M1" -> F and answers F: a wrong merge base, with no
// error, from bytes warden never read.
func newForgedChain(t *testing.T) *chain {
	t.Helper()
	return buildChain(t, true)
}

func buildChain(t *testing.T, forge bool) *chain {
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

	if !forge {
		return c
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

// wantBaseB asserts the verified merge base is B, the commits' own answer.
func (c *chain) wantBaseB(t *testing.T) {
	t.Helper()
	got, err := c.r.VerifiedMergeBaseOf(c.m2, c.f)
	if err != nil || got != c.b {
		t.Fatalf("VerifiedMergeBaseOf = %q, %v; the commits say B (%s)", got, err, c.b[:8])
	}
}

// wantIncomplete asserts the verified merge base refuses: M1 is missing
// from the clone, so no answer (F from the forged store, or "no merge
// base") may come back.
func (c *chain) wantIncomplete(t *testing.T) {
	t.Helper()
	got, err := c.r.VerifiedMergeBaseOf(c.m2, c.f)
	if err == nil {
		t.Fatalf("VerifiedMergeBaseOf = %q with M1 missing; want an error, never F (%s) or no base", got, c.f[:8])
	}
	// warden's own refusal, before git runs: what git does with the gap
	// differs by version (Apple git 2.54 fails, CI's Linux git answers "no
	// merge base"), so its error is not the one to rely on.
	if !strings.Contains(err.Error(), "the history is incomplete") || !strings.Contains(err.Error(), c.m1) {
		t.Errorf("the error must name the missing commit as warden found it: %v", err)
	}
}

// shallowListing writes a shallow file that names M1: git then treats M1 as
// a root, M2 and F share no history, and merge-base answers "no merge base",
// which a caller would take for the gate's own fallback case.
func (c *chain) shallowListing(t *testing.T) []byte {
	t.Helper()
	return []byte(c.m1 + "\n")
}

// warden#457 review: git init copies its template into the view. A template
// (GIT_TEMPLATE_DIR, or init.templateDir in global config) can carry
// objects/info/alternates, pointing the view at another object store, or a
// shallow file, cutting its history short. Neither may reach the view.
func TestVerifiedView_IgnoresAnInitTemplate(t *testing.T) {
	plant := func(t *testing.T, via string, files map[string][]byte) {
		t.Helper()
		tmpl := t.TempDir()
		for name, data := range files {
			path := filepath.Join(tmpl, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if via == "GIT_TEMPLATE_DIR" {
			t.Setenv("GIT_TEMPLATE_DIR", tmpl)
			return
		}
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[init]\n\ttemplateDir = "+tmpl+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	}
	for _, via := range []string{"GIT_TEMPLATE_DIR", "init.templateDir"} {
		t.Run(via+"/shallow", func(t *testing.T) {
			c := newChain(t)
			plant(t, via, map[string][]byte{"shallow": c.shallowListing(t)})
			c.wantBaseB(t)
		})
		t.Run(via+"/alternates", func(t *testing.T) {
			c := newForgedChain(t)
			plant(t, via, map[string][]byte{"objects/info/alternates": []byte(c.attackerStore + "\n")})
			c.wantIncomplete(t)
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

// The environment's alternates never reach the view, end to end: with M1
// missing from the clone, the forged M1 they offer is not used.
func TestVerifiedView_IgnoresAlternatesInTheEnvironment(t *testing.T) {
	c := newForgedChain(t)
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", c.attackerStore)
	c.wantIncomplete(t)
}

// Other GIT_* variables that would redirect the view's history never reach
// it: a shallow file naming M1 (no merge base), a graft making F M2's parent
// (merge base F), and another object directory.
func TestVerifiedView_IgnoresGitEnvironmentThatRedirectsHistory(t *testing.T) {
	c := newChain(t)
	shallow := filepath.Join(t.TempDir(), "shallow")
	if err := os.WriteFile(shallow, c.shallowListing(t), 0o644); err != nil {
		t.Fatal(err)
	}
	grafts := filepath.Join(t.TempDir(), "grafts")
	if err := os.WriteFile(grafts, []byte(c.m2+" "+c.f+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"GIT_SHALLOW_FILE":     shallow,
		"GIT_GRAFT_FILE":       grafts,
		"GIT_OBJECT_DIRECTORY": t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			c.wantBaseB(t)
		})
	}
}

// A commit missing from the clone's history (not behind a shallow boundary)
// is an error on every git: some answer "no merge base" for a gap.
func TestVerifiedView_RefusesAnIncompleteHistory(t *testing.T) {
	newForgedChain(t).wantIncomplete(t)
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

// warden#457 re-review: a planted .git/shallow naming M1 makes M1 a
// boundary the view accepts, so M2 and F share no history inside it and
// merge-base answers "no merge base", the gate's fallback case, which
// lets whoever wrote the shallow file choose the base. When the walk
// reached a shallow boundary, "no merge base" cannot be told from a
// history cut short, so it is an error.
func TestVerifiedView_NoMergeBaseBehindAShallowBoundaryIsAnError(t *testing.T) {
	c := newChain(t)
	if err := os.WriteFile(filepath.Join(c.r.Dir, ".git", "shallow"), c.shallowListing(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.r.MergeBaseOf(c.m2, c.f); got != "" {
		t.Fatalf("the fixture is wrong: with M1 shallow, git should find no merge base, found %s", got)
	}
	got, err := c.r.VerifiedMergeBaseOf(c.m2, c.f)
	if err == nil {
		t.Fatalf("VerifiedMergeBaseOf = (%q, nil) behind a shallow boundary; want an error, not the fallback case", got)
	}
	if !strings.Contains(err.Error(), "shallow") {
		t.Errorf("the error must say the history is cut short by a shallow boundary: %v", err)
	}
}
