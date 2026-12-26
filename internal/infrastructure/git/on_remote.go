package git

import (
	"context"
	"strings"
)

const headsPrefix = "refs/heads/"

// OnRemoteBranch reports whether a branch of remote holds commit now. The
// remote is asked: what this clone remembers of it can be out of date.
//
// A branch whose tip this clone does not have counts when the clone last saw it
// holding commit: somebody pushed on top since. A "no" can therefore be wrong,
// for a branch this clone never fetched; a "yes" only when such a branch was
// rewritten meanwhile.
func (r *Repo) OnRemoteBranch(ctx context.Context, remote, commit string) (bool, error) {
	if err := refuseOption(remote, commit); err != nil {
		return false, err
	}
	out, err := r.runCtx(ctx, "ls-remote", "--heads", "--", remote)
	if err != nil {
		return false, redactErr(err, remote)
	}
	tips := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		oid, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || !IsObjectID(oid) {
			continue
		}
		if oid == commit {
			return true, nil
		}
		tips[strings.TrimPrefix(ref, headsPrefix)] = oid
	}
	tracking := "refs/remotes/" + remote + "/"
	seen, err := r.runCtx(ctx, "for-each-ref", "--contains", commit, "--format=%(refname)", tracking)
	if err != nil {
		return false, err
	}
	for _, ref := range strings.Fields(seen) {
		tip, ok := tips[strings.TrimPrefix(ref, tracking)]
		if !ok {
			continue // deleted on the remote
		}
		if _, err := r.runCtx(ctx, "cat-file", "-e", tip+"^{commit}"); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return true, nil // this clone does not have the tip
		}
		if holds, err := r.IsAncestor(commit, tip); holds || err != nil {
			return holds, err
		}
	}
	return false, nil
}
