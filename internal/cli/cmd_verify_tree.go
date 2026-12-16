package cli

import (
	"fmt"
	"io"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// treeVerifyRequest is what `warden verify` was asked about the proof key.
type treeVerifyRequest struct {
	key     domain.ProofKey
	branch  string
	runner  string
	exclude []string
}

// refuse names why the invocation cannot be served, or "" when it can. The
// tree key is checked under exactly the inputs its decision is made from: one
// commit, an explicitly pinned key (a roster read from the checkout under
// test cannot vouch for reuse onto that checkout), and a local proof.
func (r treeVerifyRequest) refuse(keys, rangeSpec string, extraChecks, external bool) string {
	if r.key != domain.ProofKeyTree {
		if r.branch != "" || r.runner != "" || len(r.exclude) > 0 {
			return "--branch, --runner and --exclude apply only with --proof-key tree"
		}
		return ""
	}
	switch {
	case strings.TrimSpace(r.branch) == "":
		return "--proof-key tree needs --branch: the branch the commit is gated for decides its effective policy"
	case strings.TrimSpace(r.runner) == "":
		return "--proof-key tree needs --runner: the runner identity covers the toolchain and environment the probe cannot see"
	case len(splitList(keys)) == 0:
		return "--proof-key tree needs a pinned --key; a roster read from the checkout under test cannot vouch for reuse onto that checkout"
	case rangeSpec != "":
		return "--proof-key tree verifies a single commit; it does not combine with --range"
	case extraChecks:
		return "--proof-key tree does not combine with --requirements, --container-steps or --min-profile"
	case external:
		return "--proof-key tree reuses only local warden runs; it does not combine with --allow-external or --require-external"
	}
	return ""
}

// printVerifyTree renders a tree-keyed verdict. A proof reached through
// another commit names that commit, so nobody reads it as the commit's own.
func printVerifyTree(w io.Writer, res service.VerifyResult, pinned bool) {
	if res.Validated && res.ProofKey == domain.ProofKeyTree && res.Record != nil {
		_, _ = fmt.Fprintf(w, "validated %s — proven by %s (tree-scoped proof: identical tree, matching fingerprint; %s, %d steps, chain-intact%s)\n",
			short(res.SHA), short(res.ProvenCommit), res.Record.RunID, len(res.Record.StepsRun), signerNote(res))
		return
	}
	if res.Validated {
		printVerify(w, res, pinned)
		return
	}
	if res.TreeRefusal != "" {
		_, _ = fmt.Fprintf(w, "unverified %s — tree reuse refused: %s; run the checks\n", short(res.SHA), res.TreeRefusal)
		return
	}
	if len(res.TreeCandidates) == 0 {
		printVerify(w, res, pinned)
		_, _ = fmt.Fprintln(w, "  no proof of an identical tree was found")
		return
	}
	_, _ = fmt.Fprintf(w, "unverified %s — a proof of the same tree exists, but cannot stand for this commit; run the checks\n", short(res.SHA))
	for _, c := range res.TreeCandidates {
		_, _ = fmt.Fprintf(w, "  %s: %s\n", short(c.Commit), strings.Join(c.Refusals, "; "))
	}
}
