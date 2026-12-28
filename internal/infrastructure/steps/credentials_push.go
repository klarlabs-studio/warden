package steps

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
)

// maxPushFindings bounds what one push reports of its commits.
const maxPushFindings = 20

// maxParentBytes bounds what is read of a file as it was before.
const maxParentBytes = 64 << 20

// pushSecret is one secret in one file, whatever commit it is in.
type pushSecret struct{ path, text string }

// pushSecrets is what the new commits of a push add.
type pushSecrets struct {
	findings  []domain.Finding
	reported  map[pushSecret]bool
	unread    []string // files over the size limit
	shallow   int      // commits at the edge of a shallow clone, not read
	elsewhere int      // commits of another remote's default branch, not read
}

// commitFile is a file as a new commit has it and as its parents had it. In a
// merge it is one that differs from every parent, so that somebody wrote it
// there: what only came from one side is not in the list.
type commitFile struct {
	commit, path, blob string
	parents            []string
}

// secretsOfPush reads what each commit adds that is new to the target of the
// push; see knownThere. It compares
// the files' contents, not a diff: .gitattributes can keep a file out of a
// diff. What a parent already had is not added, so nobody is stopped for
// removing an old one.
func secretsOfPush(ctx context.Context, sc application.StepContext) (pushSecrets, error) {
	out := pushSecrets{reported: map[pushSecret]bool{}}
	there, defaults, err := knownThere(ctx, sc)
	if err != nil {
		return out, err
	}
	commits, err := newCommits(ctx, sc.WorktreeDir, there, defaults)
	if err != nil {
		return out, err
	}
	if len(defaults) > 0 {
		sent, err := newCommits(ctx, sc.WorktreeDir, there, nil)
		if err != nil {
			return out, err
		}
		out.elsewhere = len(sent) - len(commits)
	}
	files, shallow, err := filesOfCommits(ctx, sc.WorktreeDir, commits)
	out.shallow = shallow
	if err != nil || len(files) == 0 {
		return out, err
	}
	blobs := make([]string, 0, len(files))
	for _, f := range files {
		blobs = append(blobs, f.blob)
	}
	seen := map[string][]secret{}
	large, err := readBlobs(ctx, sc.WorktreeDir, blobs, maxScanBytes, seen)
	if err != nil {
		return out, err
	}
	// Only the parents of a file with a secret matter.
	var before []string
	for _, f := range files {
		if len(seen[f.blob]) > 0 {
			for _, blob := range f.parents {
				// One that is new in this push itself and was not read does
				// not show that the secret is old.
				if !large[blob] {
					before = append(before, blob)
				}
			}
		}
		if large[f.blob] && !slices.Contains(out.unread, f.path) {
			out.unread = append(out.unread, f.path)
		}
	}
	// Read on their own, and larger ones too: a secret that a large file had
	// before is not new.
	old := map[string][]secret{}
	if _, err := readBlobs(ctx, sc.WorktreeDir, before, maxParentBytes, old); err != nil {
		return out, err
	}
	why, more := "", 0
	for _, f := range files {
		line := 0
		for _, s := range seen[f.blob] {
			key := pushSecret{f.path, s.text}
			if out.reported[key] || slices.ContainsFunc(f.parents, func(blob string) bool {
				return slices.ContainsFunc(old[blob], func(had secret) bool { return had.text == s.text })
			}) {
				continue
			}
			out.reported[key] = true
			if s.line == line {
				continue
			}
			line = s.line
			if len(out.findings) >= maxPushFindings {
				more++
				continue
			}
			if why == "" {
				why = wayOut(ctx, sc)
			}
			out.findings = append(out.findings, s.finding(f.path, "in commit "+f.commit[:12]+": looks like a live "+s.kind()+
				". This push would publish that commit; removing the secret in a later one does not take it out.", why))
		}
	}
	if more > 0 {
		out.findings = append(out.findings, domain.Finding{
			Severity: domain.SeverityHigh, Rule: "credentials/more", Why: why,
			Message: fmt.Sprintf("%d more like these in the new commits of this push", more),
		})
	}
	return out, nil
}

// wayOut says how a secret leaves commits that are not pushed yet.
func wayOut(ctx context.Context, sc application.StepContext) string {
	const first = "If it was ever pushed or shared, revoke it at its issuer first. Save uncommitted work (`git stash`). Then make one commit of the unpushed ones: "
	const last = "take the secret out of the files, `git add` them and `git commit`. For a false alarm, change the line the same way."
	base, name, out := pushedBase(ctx, sc)
	if out {
		// The branch itself is pushed, and these are rebased copies of it.
		const known = "The commits this one was rebased from are on a remote already, so the secret is out: revoke it at its issuer first. Save uncommitted work (`git stash`). "
		if base == "" {
			return known + "Then make new commits without it and " + last
		}
		return known + "Then make one commit of the branch: `git reset --soft " + base[:12] + "` (where it left " + name + "), " + last
	}
	if base == "" {
		return first + "`git checkout --orphan NEW-BRANCH` (nothing of this branch is on a remote yet), " + last
	}
	if name != "" {
		name += ", "
	}
	return first + "`git reset --soft " + base[:12] + "` (" + name + "the newest pushed commit it builds on), " + last
}

// knownThere says, as arguments for rev-list, which commits a push need not be
// stopped for. There is one entry in there for each place the push can go to,
// with what that place has; a commit counts as known only if all of them have
// it. defaults are the default branches of all remotes, such as a fork's
// original, whose commits nobody here can rewrite. A commit that is only on
// another branch of another remote, a private backup for example, is new.
func knownThere(ctx context.Context, sc application.StepContext) (there [][]string, defaults []string, err error) {
	list, err := objectsOut(ctx, sc.WorktreeDir, nil, "remote")
	if err != nil {
		return nil, nil, err
	}
	remotes := strings.Fields(string(list))
	for _, target := range pushTargets(sc, remotes) {
		var has []string // a URL has no refs here: nothing says what is there
		if slices.Contains(remotes, target) && pushesWhereItFetches(ctx, sc.WorktreeDir, target) {
			has = []string{"--remotes=" + target}
		}
		there = append(there, has)
	}
	for _, remote := range remotes {
		// Older versions of git set HEAD only in a clone.
		for _, branch := range []string{"HEAD", "main", "master"} {
			if ref := "refs/remotes/" + remote + "/" + branch; refExists(ctx, sc.WorktreeDir, ref) {
				defaults = append(defaults, ref)
				break
			}
		}
	}
	return there, defaults, nil
}

// pushesWhereItFetches reports whether the refs this clone has of remote tell
// what a push finds there. A push URL can name another repository. The same one
// by SSH and by HTTPS counts as one.
func pushesWhereItFetches(ctx context.Context, dir, remote string) bool {
	fetch, err := objectsOut(ctx, dir, nil, "remote", "get-url", "--", remote)
	if err != nil {
		return false
	}
	push, err := objectsOut(ctx, dir, nil, "remote", "get-url", "--push", "--all", "--", remote)
	if err != nil {
		return false
	}
	for url := range strings.Lines(string(push)) {
		if repositoryOf(url) != repositoryOf(string(fetch)) {
			return false
		}
	}
	return true
}

// repositoryOf is the host and path of a URL, however it is reached.
func repositoryOf(raw string) string {
	raw = strings.TrimSpace(raw)
	rest := raw
	if scheme, after, ok := strings.Cut(raw, "://"); ok {
		host, path, _ := strings.Cut(after, "/")
		host = host[strings.LastIndex(host, "@")+1:]
		if name, port, ok := strings.Cut(host, ":"); ok && (scheme == "https" && port == "443" || scheme == "ssh" && port == "22") {
			host = name
		}
		rest = strings.ToLower(host) + "/" + path
	} else if host, path, ok := strings.Cut(raw, ":"); ok && !strings.Contains(host, "/") {
		rest = strings.ToLower(host[strings.LastIndex(host, "@")+1:]) + "/" + strings.TrimPrefix(path, "/")
	}
	return strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
}

// pushTargets are the places the commits can go to: where git pushes, and the
// remote warden pushes to itself after a step rewrote the branch or to open a
// PR. When nobody knows where git pushes, it can be any remote.
func pushTargets(sc application.StepContext, remotes []string) []string {
	own := remoteOf(sc)
	switch {
	case sc.AttestOnly || len(remotes) == 0:
		return []string{own}
	case sc.PushTarget == "":
		return remotes
	case sc.PushTarget != own && slices.Contains(remotes, own):
		return []string{sc.PushTarget, own}
	}
	return []string{sc.PushTarget}
}

// newCommits lists the commits that at least one of the places in there does
// not have and that are not in defaults, oldest first.
func newCommits(ctx context.Context, dir string, there [][]string, defaults []string) ([]string, error) {
	list := func(known []string) ([]string, error) {
		out, err := objectsOut(ctx, dir, nil, append([]string{"rev-list", "--reverse", "--topo-order", "HEAD", "--not"}, append(slices.Clone(known), defaults...)...)...)
		return strings.Fields(string(out)), err
	}
	if len(there) == 1 {
		return list(there[0])
	}
	missing := map[string]bool{}
	for _, known := range there {
		commits, err := list(known)
		if err != nil {
			return nil, err
		}
		for _, commit := range commits {
			missing[commit] = true
		}
	}
	all, err := list(nil) // for the order
	return slices.DeleteFunc(all, func(commit string) bool { return !missing[commit] }), err
}

// pushedBase is the newest commit of the branch that knownThere names, and a
// name for it. It is read from the user's own branch: the commits in the worktree may
// be rebased ones, whose base the user's branch does not have. pushed says that
// the user's branch itself is on a remote; base is then where it left the branch
// it goes into.
func pushedBase(ctx context.Context, sc application.StepContext) (base, name string, pushed bool) {
	tip := "refs/heads/" + sc.Branch
	if sc.Branch == "" || !refExists(ctx, sc.WorktreeDir, tip) {
		tip = "HEAD"
	}
	git := func(args ...string) []string {
		out, err := objectsOut(ctx, sc.WorktreeDir, nil, args...)
		if err != nil {
			return nil
		}
		return strings.Fields(string(out))
	}
	there, defaults, err := knownThere(ctx, sc)
	if err != nil {
		return "", "", false
	}
	pushed = true
	for _, has := range there {
		known := append(append([]string{"--not"}, has...), defaults...)
		if n := git(append([]string{"rev-list", "--count", tip}, known...)...); len(n) == 1 && n[0] == "0" {
			continue // this place has the whole branch
		}
		pushed = false
		here := newestKnown(git, tip, known)
		if here == "" {
			return "", "", false
		}
		// Where the places differ, only what all of them have can stay.
		if base != "" && base != here {
			shared := git("merge-base", base, here)
			if len(shared) == 0 {
				return "", "", false
			}
			here = shared[0]
		}
		base = here
	}
	if pushed {
		if into, _ := resolveIntegrationBase(ctx, sc); into != "" {
			if at := git("merge-base", tip, into); len(at) > 0 {
				return at[0], into, true
			}
		}
		return "", "", true
	}
	if n := git("name-rev", "--name-only", "--no-undefined", "--refs=refs/remotes/*", "--exclude=refs/remotes/*/HEAD", base); len(n) == 1 {
		name = strings.TrimPrefix(n[0], "remotes/")
	}
	return base, name, false
}

// newestKnown is the newest commit in known that tip builds on.
func newestKnown(git func(args ...string) []string, tip string, known []string) string {
	edge := func(more ...string) []string {
		var out []string
		for _, line := range git(append(append([]string{"rev-list", "--boundary", tip}, more...), known...)...) {
			if commit, ok := strings.CutPrefix(line, "-"); ok {
				out = append(out, commit)
			}
		}
		return out
	}
	// After a merge from main there are several; the newest contains the others.
	// Where none does, the one the branch itself was built on.
	all := edge()
	if len(all) > 1 {
		if newest := git(append([]string{"merge-base", "--independent"}, all...)...); len(newest) > 0 {
			all = newest
		}
	}
	if len(all) > 1 {
		if own := edge("--first-parent"); len(own) > 0 {
			all = own
		}
	}
	if len(all) == 0 {
		return ""
	}
	return all[0]
}

// filesOfCommits lists what the commits change, in their order. The oldest
// commits of a shallow clone are left out: they came from a remote, and without
// their parents nothing says what they added.
func filesOfCommits(ctx context.Context, dir string, commits []string) (files []commitFile, edge int, err error) {
	shallow, err := shallowCommits(ctx, dir)
	if err != nil {
		return nil, 0, err
	}
	var ask bytes.Buffer
	for _, commit := range commits {
		if shallow[commit] {
			edge++
			continue
		}
		ask.WriteString(commit + "\n")
	}
	if ask.Len() == 0 {
		return nil, edge, nil
	}
	out, err := objectsOut(ctx, dir, &ask, "diff-tree", "--stdin", "--root", "-r", "-c", "-z", "--raw", "--no-abbrev", "--no-renames")
	if err != nil {
		return nil, 0, err
	}
	files, err = parseCommitFiles(string(out))
	return files, edge, err
}

func shallowCommits(ctx context.Context, dir string) (map[string]bool, error) {
	path, err := objectsOut(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-path", "shallow")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(strings.TrimSuffix(string(path), "\n"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := map[string]bool{}
	for commit := range strings.FieldsSeq(string(data)) {
		out[commit] = true
	}
	return out, nil
}

// parseCommitFiles reads `diff-tree --stdin -c -z --raw`: a commit id, then for
// each file ":" once per parent, the modes and ids of the parents and the
// commit, the status, and the path as the next field.
func parseCommitFiles(out string) ([]commitFile, error) {
	const gitlink = "160000"
	var files []commitFile
	commit := ""
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i < len(fields); i++ {
		field := strings.TrimPrefix(fields[i], "\n")
		if !strings.HasPrefix(field, ":") {
			commit = strings.TrimSpace(field)
			continue
		}
		parents := len(field) - len(strings.TrimLeft(field, ":"))
		parts := strings.Fields(field[parents:])
		i++
		if len(parts) != 2*(parents+1)+1 || i >= len(fields) || len(commit) < 40 {
			return nil, fmt.Errorf("git diff-tree: cannot read %q", field)
		}
		modes, ids := parts[:parents+1], parts[parents+1:2*(parents+1)]
		f := commitFile{commit: commit, path: fields[i], blob: ids[parents]}
		if strings.Trim(f.blob, "0") == "" || modes[parents] == gitlink {
			continue // deleted, or another repository's commit
		}
		for p, id := range ids[:parents] {
			if strings.Trim(id, "0") != "" && modes[p] != gitlink {
				f.parents = append(f.parents, id)
			}
		}
		files = append(files, f)
	}
	return files, nil
}

// readBlobs adds the secrets of each blob to seen, and returns the blobs over
// the size limit. One that is missing is an error.
func readBlobs(ctx context.Context, dir string, blobs []string, limit int64, seen map[string][]secret) (large map[string]bool, err error) {
	large = map[string]bool{}
	var ask bytes.Buffer
	asked := map[string]bool{}
	for _, blob := range blobs {
		if _, done := seen[blob]; !done && !asked[blob] {
			asked[blob] = true
			ask.WriteString(blob + "\n")
		}
	}
	if ask.Len() == 0 {
		return large, nil
	}
	sizes, err := objectsOut(ctx, dir, &ask, "cat-file", "--batch-check")
	if err != nil {
		return nil, err
	}
	var small bytes.Buffer
	for line := range strings.Lines(string(sizes)) {
		id, size, err := blobHeader(line)
		if err != nil {
			return nil, err
		}
		if size > limit {
			large[id], seen[id] = true, nil
			continue
		}
		small.WriteString(id + "\n")
	}
	return large, streamBlobs(ctx, dir, &small, seen)
}

func streamBlobs(ctx context.Context, dir string, ids *bytes.Buffer, seen map[string][]secret) error {
	if ids.Len() == 0 {
		return nil
	}
	want := bytes.Count(ids.Bytes(), []byte("\n")) // before git reads them
	cmd := objectsCmd(ctx, dir, "cat-file", "--batch")
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = ids, &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	read := func() error {
		in := bufio.NewReader(stdout)
		for range want {
			header, err := in.ReadString('\n')
			if err != nil {
				return fmt.Errorf("git cat-file: %w", err)
			}
			id, size, err := blobHeader(header)
			if err != nil {
				return err
			}
			content := make([]byte, size+1) // and the line break after it
			if _, err := io.ReadFull(in, content); err != nil {
				return fmt.Errorf("git cat-file: %w", err)
			}
			seen[id] = secretsIn(content[:size])
		}
		return nil
	}
	if err := read(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git cat-file: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// blobHeader reads "ID blob SIZE", which cat-file writes for a blob it has.
func blobHeader(line string) (id string, size int64, err error) {
	parts := strings.Fields(line)
	if len(parts) != 3 || parts[1] != "blob" {
		return "", 0, fmt.Errorf("git has no content for %s", strings.TrimSpace(line))
	}
	size, err = strconv.ParseInt(parts[2], 10, 64)
	return parts[0], size, err
}

// objectsCmd is git reading the objects as a push sends them: neither
// refs/replace nor grafts change what it sees.
func objectsCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(scrubbedEnv(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull, "LC_ALL=C")
	return cmd
}

func objectsOut(ctx context.Context, dir string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := objectsCmd(ctx, dir, args...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = stdin, &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
