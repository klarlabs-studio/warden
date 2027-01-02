package git

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Verified object reads (warden#456, kiln#239).
//
// git does not check that an object's bytes hash to its id when it reads a
// loose file or a pack entry. It checks what it peels with parse_object (a
// `rev-parse X^{tree}`), and nothing it reads in a walk (`merge-base`,
// `rev-list`, `diff`) or through `show X:path`. A process that can write
// .git/objects can then make an id read as other bytes: another commit,
// another tree, another .warden.yaml. A trust decision made on those bytes
// is made on objects nobody committed.
//
// So every object a verify's decision rests on is read here: once, through
// `cat-file --batch`, with its id recomputed from "<type> <size>\0" and the
// bytes, in the repository's object format, and refused on a mismatch. warden
// parses commits, trees and tags itself from the verified bytes. Where git
// must walk (merge-base, first-parent history, a tree diff), it walks a
// private repository holding only objects read and verified here and
// rewritten by warden (verifiedView), so the walk never sees the clone.

// errObjectMissing is an object the store does not hold.
var errObjectMissing = errors.New("object missing")

// HashMismatchError is an object whose bytes do not hash to its id: the
// store serves another object's bytes under it.
type HashMismatchError struct {
	ID, Type, Hashed string
}

func (e *HashMismatchError) Error() string {
	return fmt.Sprintf("git: object %s does not hash to its id: the object store holds the bytes of %s %s under it, so it is refused", e.ID, e.Type, e.Hashed)
}

// maxObjectSize bounds a single read; no commit, tree or configuration
// warden decides on comes near it.
const maxObjectSize = 256 << 20

// objectReader reads hash-verified objects through one `cat-file --batch`.
type objectReader struct {
	format string
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	stderr bytes.Buffer
}

// openObjects starts a verified reader over r's object store. Close it.
func (r *Repo) openObjects() (*objectReader, error) {
	format, err := r.ObjectFormat()
	if err != nil {
		return nil, err
	}
	cmd := objectsCmd(r.Dir, "cat-file", "--batch")
	cmd.Env = withoutAlternates(cmd.Env)
	o := &objectReader{format: format, cmd: cmd}
	cmd.Stderr = &o.stderr
	if o.in, err = cmd.StdinPipe(); err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	o.out = bufio.NewReader(stdout)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %w", err)
	}
	return o, nil
}

// Close stops the reader.
func (o *objectReader) Close() error {
	_ = o.in.Close()
	return o.cmd.Wait()
}

// read returns the object oid, hash-verified: its type and its bytes. An
// object the store does not hold is errObjectMissing; bytes that do not hash
// to oid are an error that names the object they are.
func (o *objectReader) read(oid string) (typ string, content []byte, err error) {
	if !IsObjectID(oid) || len(oid) != hashHexLen(o.format) {
		return "", nil, fmt.Errorf("git: %q is not a full %s object id", oid, o.format)
	}
	if _, err := io.WriteString(o.in, oid+"\n"); err != nil {
		return "", nil, o.failed(err)
	}
	header, err := o.out.ReadString('\n')
	if err != nil {
		return "", nil, o.failed(err)
	}
	f := strings.Fields(header)
	if len(f) == 2 && f[0] == oid && f[1] == "missing" {
		return "", nil, fmt.Errorf("git: %s: %w", oid, errObjectMissing)
	}
	if len(f) != 3 || f[0] != oid {
		return "", nil, fmt.Errorf("git cat-file --batch: unexpected answer for %s: %q", oid, strings.TrimSpace(header))
	}
	size, err := strconv.Atoi(f[2])
	if err != nil || size < 0 || size > maxObjectSize {
		return "", nil, fmt.Errorf("git cat-file --batch: %s: size %q", oid, f[2])
	}
	buf := make([]byte, size+1)
	if _, err := io.ReadFull(o.out, buf); err != nil {
		return "", nil, o.failed(err)
	}
	if buf[size] != '\n' {
		return "", nil, fmt.Errorf("git cat-file --batch: %s: unterminated object", oid)
	}
	typ, content = f[1], buf[:size]
	if got := objectID(o.format, typ, content); got != oid {
		return "", nil, &HashMismatchError{ID: oid, Type: typ, Hashed: got}
	}
	return typ, content, nil
}

func (o *objectReader) failed(err error) error {
	return fmt.Errorf("git cat-file --batch: %w: %s", err, strings.TrimSpace(o.stderr.String()))
}

// peelCommit reads oid and follows annotated tags to a commit.
func (o *objectReader) peelCommit(oid string) (id string, content []byte, err error) {
	for range 16 {
		typ, content, err := o.read(oid)
		if err != nil {
			return "", nil, err
		}
		if typ == "commit" {
			return oid, content, nil
		}
		if typ != "tag" {
			return "", nil, fmt.Errorf("git: %s is a %s, not a commit", oid, typ)
		}
		if oid, err = tagTarget(content); err != nil {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("git: %s: too many nested tags", oid)
}

// tree reads oid as a tree, verified, and parses its entries.
func (o *objectReader) tree(oid string) ([]treeEntry, error) {
	typ, content, err := o.read(oid)
	if err != nil {
		return nil, err
	}
	if typ != "tree" {
		return nil, fmt.Errorf("git: %s is a %s, not a tree", oid, typ)
	}
	return treeEntries(o.format, content)
}

// isHex reports whether s is non-empty lowercase hex: a notes fanout
// directory's name.
func isHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return s != ""
}

// commitTree and commitParents read a commit's headers from its bytes.
func commitHeaders(content []byte) (tree string, parents []string, err error) {
	for line := range strings.SplitSeq(string(content), "\n") {
		if line == "" {
			break // end of headers
		}
		key, value, _ := strings.Cut(line, " ")
		switch {
		case key == "tree" && tree == "" && parents == nil:
			tree = value
		case key == "parent" && tree != "":
			parents = append(parents, value)
		}
	}
	if !IsObjectID(tree) {
		return "", nil, errors.New("git: commit without a tree")
	}
	for _, p := range parents {
		if !IsObjectID(p) {
			return "", nil, fmt.Errorf("git: commit with a malformed parent %q", p)
		}
	}
	return tree, parents, nil
}

// tagTarget is the object an annotated tag names.
func tagTarget(content []byte) (string, error) {
	first, _, _ := strings.Cut(string(content), "\n")
	if obj, ok := strings.CutPrefix(first, "object "); ok && IsObjectID(obj) {
		return obj, nil
	}
	return "", errors.New("git: tag without an object")
}

type treeEntry struct {
	mode, name, oid string
}

// treeEntries parses a tree object's bytes: "<mode> <name>\0<raw id>"...
func treeEntries(format string, content []byte) ([]treeEntry, error) {
	size := hashHexLen(format) / 2
	var out []treeEntry
	for len(content) > 0 {
		sp := bytes.IndexByte(content, ' ')
		nul := bytes.IndexByte(content, 0)
		if sp <= 0 || nul <= sp+1 || len(content) < nul+1+size {
			return nil, errors.New("git: malformed tree")
		}
		out = append(out, treeEntry{
			mode: string(content[:sp]),
			name: string(content[sp+1 : nul]),
			oid:  hex.EncodeToString(content[nul+1 : nul+1+size]),
		})
		content = content[nul+1+size:]
	}
	return out, nil
}

// entryIsTree and entryIsFile classify a tree entry by its mode.
func entryIsTree(mode string) bool { return mode == "40000" || mode == "040000" }
func entryIsFile(mode string) bool {
	return mode == "100644" || mode == "100755" || mode == "120000" || mode == "100664"
}

// resolveObject names rev as an object id without reading any object: a
// full id is itself, anything else is resolved by git as a revision.
func (r *Repo) resolveObject(rev string) (string, error) {
	if IsObjectID(rev) {
		return rev, nil
	}
	if err := refuseOption(rev); err != nil {
		return "", err
	}
	return r.runObjects("rev-parse", "--verify", "--quiet", "--end-of-options", rev)
}

// commitOf reads rev's commit, verified: its tree and parents.
func (r *Repo) commitOf(o *objectReader, rev string) (tree string, parents []string, err error) {
	oid, err := r.resolveObject(rev)
	if err != nil {
		return "", nil, err
	}
	_, content, err := o.peelCommit(oid)
	if err != nil {
		return "", nil, err
	}
	return commitHeaders(content)
}

// withoutAlternates drops GIT_ALTERNATE_OBJECT_DIRECTORIES: objects from
// another store would be read past every check here.
func withoutAlternates(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_ALTERNATE_OBJECT_DIRECTORIES=") {
			out = append(out, kv)
		}
	}
	return out
}

// verifiedView is a private bare repository holding only objects read from
// src, hash-verified, and written by warden itself, so a git walk over it
// sees nothing the clone's store could substitute. It has no refs, no
// commit-graph, no alternates, no replace refs and no grafts; the clone's
// shallow boundary is copied, so a walk stops where the clone's history does.
type verifiedView struct {
	src     *Repo
	objects *objectReader
	dir     string
	written map[string]bool
	// shallow are the clone's shallow commits: their parents are not in the
	// clone, and git does not read them.
	shallow map[string]bool
}

// reachesShallow reports whether the history of any of oids, as the view
// holds it, includes a shallow commit: that history is cut short there, so
// an absence of common history in it proves nothing about the commits' real
// history. It is judged from the commits' own ancestry, not from what
// earlier walks copied: in a view shared by a verify (#459), one walk
// reaching the boundary says nothing about another walk's commits.
func (v *verifiedView) reachesShallow(oids ...string) (bool, error) {
	if len(v.shallow) == 0 {
		return false, nil
	}
	out, err := v.git(append([]string{"rev-list"}, oids...)...)
	if err != nil {
		return false, err
	}
	for _, oid := range strings.Fields(out) {
		if v.shallow[oid] {
			return true, nil
		}
	}
	return false, nil
}

func (r *Repo) openVerifiedView() (*verifiedView, error) {
	objects, err := r.openObjects()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "warden-verified-")
	if err != nil {
		_ = objects.Close()
		return nil, err
	}
	v := &verifiedView{src: r, objects: objects, dir: dir, written: map[string]bool{}, shallow: map[string]bool{}}
	// --template= copies no template: a template (GIT_TEMPLATE_DIR, or
	// init.templateDir in any config) can carry objects/info/alternates, a
	// commit-graph or a shallow file, and would point the view's walks at
	// objects nobody verified.
	if _, err := v.git("init", "-q", "--bare", "--template=", "--object-format="+objects.format, dir); err != nil {
		v.Close()
		return nil, err
	}
	if shallow, err := r.run("rev-parse", "--git-path", "shallow"); err == nil {
		if !filepath.IsAbs(shallow) {
			shallow = filepath.Join(r.Dir, shallow)
		}
		if data, err := os.ReadFile(shallow); err == nil {
			if err := os.WriteFile(filepath.Join(dir, "shallow"), data, 0o600); err != nil {
				v.Close()
				return nil, err
			}
			for _, line := range strings.Fields(string(data)) {
				v.shallow[line] = true
			}
		}
	}
	return v, nil
}

// viewSession is one verified view shared by every verified walk of one
// verify (#459). Each walk copies only the commits no earlier walk copied: a
// commit in the view has its whole history there, because a walk that copies
// a commit copies its ancestry, down to the root or the shallow boundary,
// before it returns. A walk that fails may leave a commit without its
// ancestry, so the first error poisons the session: every later walk is
// refused, never answered from a partial history (#456).
type viewSession struct {
	mu    sync.Mutex
	view  *verifiedView
	err   error
	depth int
	// discardFailed makes a failed walk cost the view instead of the session
	// (SharedView).
	discardFailed bool
}

// VerifiedSession makes every verified walk until end share one view, so a
// verify reads and copies each commit once, not once per walk. Sessions nest;
// the view is removed when the outermost end runs.
func (r *Repo) VerifiedSession() (end func()) {
	return r.openSession(false)
}

// SharedView is VerifiedSession for a caller whose walks must each be answered
// as a walk in a view of its own would be: after a failed walk its view, which
// may hold a commit without its history, is thrown away and the next walk
// builds a new one. Opened inside a VerifiedSession, that session's rule holds.
func (r *Repo) SharedView() (end func()) {
	return r.openSession(true)
}

func (r *Repo) openSession(discardFailed bool) (end func()) {
	sessionsMu.Lock()
	s := r.session
	if s == nil {
		s = &viewSession{discardFailed: discardFailed}
		r.session = s
	}
	sessionsMu.Unlock()
	s.mu.Lock()
	s.depth++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.depth--
		last := s.depth == 0
		if last && s.view != nil {
			s.view.Close()
			s.view = nil
		}
		s.mu.Unlock()
		if last {
			sessionsMu.Lock()
			if r.session == s {
				r.session = nil
			}
			sessionsMu.Unlock()
		}
	}
}

// sessionsMu guards Repo.session, which Repo copies share by pointer.
var sessionsMu sync.Mutex

// withoutSession copies r without its verify session (#471 review): a copy
// did not open the session, so its walks must not join or poison it. The
// copy is taken under sessionsMu, which guards the field.
func (r *Repo) withoutSession() *Repo {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	c := *r
	c.session = nil
	return &c
}

func (r *Repo) currentSession() *viewSession {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	return r.session
}

// inVerifiedView runs fn in the session's view, or in a view of its own
// outside a session.
func (r *Repo) inVerifiedView(fn func(v *verifiedView) error) error {
	s := r.currentSession()
	if s == nil {
		v, err := r.openVerifiedView()
		if err != nil {
			return err
		}
		defer v.Close()
		return fn(v)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return fmt.Errorf("git: an earlier verified walk of this verify failed, so its view may hold a commit without its history: %w", s.err)
	}
	if s.view == nil {
		v, err := r.openVerifiedView()
		if err != nil {
			return err
		}
		s.view = v
	}
	if err := fn(s.view); err != nil {
		if s.discardFailed {
			s.view.Close()
			s.view = nil
		} else {
			s.err = err
		}
		return err
	}
	return nil
}

// Close removes the view.
func (v *verifiedView) Close() {
	_ = v.objects.Close()
	_ = os.RemoveAll(v.dir)
}

// git runs git in the view: its objects only, never another store's, and
// steered by no configuration but the view's own.
func (v *verifiedView) git(args ...string) (string, error) {
	cmd := v.cmd(args...)
	out, err := runCmd(cmd, args)
	return strings.TrimSpace(out), err
}

// viewConfig is set on every command in the view: it reads no commit-graph
// and no multi-pack index, whatever a file or a config says.
var viewConfig = []string{"-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false"}

func (v *verifiedView) cmd(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append(append([]string{noReplace}, viewConfig...), args...)...)
	cmd.Dir = v.dir
	cmd.Env = viewEnv(os.Environ())
	return cmd
}

// viewEnv is env with every GIT_* variable removed, then only what the view
// needs set: no system configuration, an empty global one, no grafts. Any
// GIT_* variable could steer the view's git elsewhere: alternates
// (GIT_ALTERNATE_OBJECT_DIRECTORIES), another object store or repository
// (GIT_OBJECT_DIRECTORY, GIT_DIR), a shallow file (GIT_SHALLOW_FILE),
// grafts, a template (GIT_TEMPLATE_DIR), or injected configuration
// (GIT_CONFIG_PARAMETERS, GIT_CONFIG_COUNT). Global and system
// configuration (init.templateDir, core settings) are shut out the same way.
func viewEnv(env []string) []string {
	out := make([]string, 0, len(env)+3)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_") {
			out = append(out, kv)
		}
	}
	return append(out, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, noGrafts)
}

// write stores a verified object in the view as a loose object.
func (v *verifiedView) write(oid, typ string, content []byte) error {
	if v.written[oid] {
		return nil
	}
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, _ = fmt.Fprintf(zw, "%s %d\x00", typ, len(content))
	_, _ = zw.Write(content)
	if err := zw.Close(); err != nil {
		return err
	}
	dir := filepath.Join(v.dir, "objects", oid[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, oid[2:]), buf.Bytes(), 0o444); err != nil {
		return err
	}
	v.written[oid] = true
	return nil
}

// addCommits copies every commit reachable from tips, verified, so the view
// holds their whole history. The clone's shallow commits are copied without
// their parents, as git treats them. Any other commit missing from the clone
// is an error: git would meet the gap in the view and, depending on the
// version, fail or answer "no merge base" (exit 1, no output) as if the
// histories were unrelated, which a caller would take for the gate's own
// fallback case.
func (v *verifiedView) addCommits(tips ...string) error {
	queue := append([]string{}, tips...)
	for len(queue) > 0 {
		oid := queue[0]
		queue = queue[1:]
		if v.written[oid] {
			continue
		}
		typ, content, err := v.objects.read(oid)
		if errors.Is(err, errObjectMissing) {
			return fmt.Errorf("git: the history is incomplete: commit %s is not in this repository and not behind its shallow boundary: %w", oid, err)
		}
		if err != nil {
			return err
		}
		if typ != "commit" {
			return fmt.Errorf("git: %s is a %s, not a commit", oid, typ)
		}
		_, parents, err := commitHeaders(content)
		if err != nil {
			return err
		}
		if err := v.write(oid, typ, content); err != nil {
			return err
		}
		if !v.shallow[oid] {
			queue = append(queue, parents...)
		}
	}
	return nil
}

// addTreeObject copies the tree or blob oid, and for a tree all it holds.
func (v *verifiedView) addTreeObject(oid, want string) ([]treeEntry, error) {
	typ, content, err := v.objects.read(oid)
	if err != nil {
		return nil, err
	}
	if typ != want {
		return nil, fmt.Errorf("git: %s is a %s, not a %s", oid, typ, want)
	}
	if err := v.write(oid, typ, content); err != nil {
		return nil, err
	}
	if typ != "tree" {
		return nil, nil
	}
	return treeEntries(v.objects.format, content)
}

// addTree copies tree oid and everything in it.
func (v *verifiedView) addTree(oid string) error {
	entries, err := v.addTreeObject(oid, "tree")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := v.addEntry(e); err != nil {
			return err
		}
	}
	return nil
}

func (v *verifiedView) addEntry(e treeEntry) error {
	switch {
	case entryIsTree(e.mode):
		return v.addTree(e.oid)
	case entryIsFile(e.mode):
		_, err := v.addTreeObject(e.oid, "blob")
		return err
	}
	return nil // a submodule's commit is not in this store, and a diff does not read it
}

// addTreeDiff copies what `git diff a b` reads: both trees, and below them
// every entry whose id differs. An entry with the same id on both sides is
// the same bytes, and git compares it by id without reading it.
func (v *verifiedView) addTreeDiff(a, b string) error {
	ea, err := v.addTreeObject(a, "tree")
	if err != nil {
		return err
	}
	eb, err := v.addTreeObject(b, "tree")
	if err != nil {
		return err
	}
	byName := map[string]treeEntry{}
	for _, e := range eb {
		byName[e.name] = e
	}
	for _, x := range ea {
		y, ok := byName[x.name]
		delete(byName, x.name)
		switch {
		case ok && x.oid == y.oid && x.mode == y.mode:
		case ok && entryIsTree(x.mode) && entryIsTree(y.mode):
			if err := v.addTreeDiff(x.oid, y.oid); err != nil {
				return err
			}
		default:
			if err := v.addEntry(x); err != nil {
				return err
			}
			if ok {
				if err := v.addEntry(y); err != nil {
					return err
				}
			}
		}
	}
	for _, y := range byName {
		if err := v.addEntry(y); err != nil {
			return err
		}
	}
	return nil
}

// rootTree reads rev (a commit, or a tree such as the empty tree) verified,
// copies a commit into the view, and returns the tree it names.
func (v *verifiedView) rootTree(rev string) (tree string, err error) {
	oid, err := v.src.resolveObject(rev)
	if err != nil {
		return "", err
	}
	typ, content, err := v.objects.read(oid)
	if err != nil {
		return "", err
	}
	switch typ {
	case "tree":
		return oid, nil
	case "commit":
		if err := v.write(oid, typ, content); err != nil {
			return "", err
		}
		tree, _, err := commitHeaders(content)
		return tree, err
	}
	return "", fmt.Errorf("git: %s is a %s, not a commit or a tree", oid, typ)
}

// commitTip resolves rev to a commit, verified, through any tags. found is
// false only when rev does not resolve at all; a ref naming an object the
// store does not hold, or bytes that do not hash to their id, are errors.
func (v *verifiedView) commitTip(rev string) (oid string, found bool, err error) {
	oid, err = v.src.resolveObject(rev)
	switch {
	case exitedWithOne(err) || (err == nil && oid == ""):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	oid, _, err = v.objects.peelCommit(oid)
	return oid, err == nil, err
}
