package cli

import (
	"fmt"
	"io"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/git"
	"go.klarlabs.de/warden/internal/service"
)

// treeVerifyRequest is what `warden verify` was asked about the proof key.
type treeVerifyRequest struct {
	key     domain.ProofKey
	branch  string
	runner  string
	exclude []string
	// noteObject pins the one note object a proof may be lent from (kiln#239).
	noteObject string
	// trustedAnchor and pushBase pin the commits warden would otherwise read
	// from refs it cannot verify (#460).
	trustedAnchor, pushBase string
	// retired are the retired signers pinned with --retired-key (#501).
	retired []domain.RetiredKey
}

// retiredKeyUsage is verify's --retired-key help. Its opening is an interface:
// Kiln reads the text between "with --proof-key " and the first ":" as the
// proof keys the flag serves, and sends the flag only to a warden that names
// the key it verifies with (kiln internal/infrastructure/provenance, serves).
// The commit-key use (#503) is described after that colon, so the opening
// still names exactly tree and equivalent. Since kiln#334, Kiln also reads
// the exact words "applies to the commit key too" to decide whether it may
// send the flag for the commit key (kiln provenance.go,
// verifyTakesRetiredForCommit): rewording that sentence silently stops Kiln
// sending it. TestRetiredKeyUsage_KilnReadsItsOpening pins both.
const retiredKeyUsage = "with --proof-key tree or equivalent: a retired signer, repeatable, pinned as <fingerprint>@<full commit id of its last_signed> (ADR 0014 §3, #501). " +
	"It applies to the commit key too, a single-commit verify and --range (#503). " +
	"A note it signed is trusted, or a proof it signed lent, only on its last_signed or an ancestor of it, read hash-verified. " +
	"It is a pin like --key: with either, .warden.yaml (for --range, the base's) is not read. " +
	"Take it from the same trusted source as --key (operator configuration, or the roster at a reviewed base); like --key, it is never read from the checkout"

// retiredKeyPins is the repeatable --retired-key flag: <fingerprint>@<full
// commit id of last_signed>. A revision or short id is refused here, as for
// --trusted-anchor: the bound must name exactly one commit.
type retiredKeyPins []domain.RetiredKey

func (p *retiredKeyPins) String() string {
	parts := make([]string, len(*p))
	for i, r := range *p {
		parts[i] = r.Key + "@" + r.LastSigned
	}
	return strings.Join(parts, ",")
}

func (p *retiredKeyPins) Set(v string) error {
	key, last, ok := strings.Cut(strings.TrimSpace(v), "@")
	key, last = strings.TrimSpace(key), strings.TrimSpace(last)
	switch {
	case !ok || key == "" || last == "":
		return fmt.Errorf("--retired-key must be <fingerprint>@<full commit id of last_signed>, got %q", v)
	case !git.IsObjectID(last):
		return fmt.Errorf("--retired-key needs the full commit id of last_signed, not a revision: %q", last)
	}
	*p = append(*p, domain.RetiredKey{Key: key, LastSigned: last})
	return nil
}

// retiredKeyExport is one pinned retired signer in verify --json.
type retiredKeyExport struct {
	Key        string `json:"key"`
	LastSigned string `json:"last_signed"`
}

// refuse names why the invocation cannot be served, or "" when it can. The
// tree key is checked under exactly the inputs its decision is made from: one
// commit, an explicitly pinned key (a roster read from the checkout under
// test cannot vouch for reuse onto that checkout), and a local proof.
func (r treeVerifyRequest) refuse(keys, rangeSpec string, extraChecks, external bool) string {
	if r.key != domain.ProofKeyTree && r.key != domain.ProofKeyEquivalent && len(r.exclude) > 0 {
		return "--exclude applies only with --proof-key tree or equivalent: it rules out candidates a proof could be lent from"
	}
	if r.noteObject != "" {
		switch {
		case r.key != domain.ProofKeyTree && r.key != domain.ProofKeyEquivalent:
			return "--note-object applies only with --proof-key tree or equivalent: it pins the note a proof is lent from"
		case !git.IsObjectID(r.noteObject):
			return "--note-object needs a full object id, not a revision: " + r.noteObject
		}
	}
	reuse := r.key == domain.ProofKeyTree || r.key == domain.ProofKeyEquivalent
	switch {
	case r.trustedAnchor != "" && !reuse:
		return "--trusted-anchor applies only with --proof-key tree or equivalent: it pins the base reuse is judged against"
	case r.trustedAnchor != "" && !git.IsObjectID(r.trustedAnchor):
		return "--trusted-anchor needs a full object id, not a revision: " + r.trustedAnchor
	case r.pushBase != "" && r.key != domain.ProofKeyTree:
		return "--push-base applies only with --proof-key tree: it pins where the push diff is measured from"
	case r.pushBase != "" && !git.IsObjectID(r.pushBase):
		return "--push-base needs a full object id, not a revision: " + r.pushBase
	}
	if r.key == domain.ProofKeyEquivalent {
		return r.refuseEquivalent(keys, rangeSpec, extraChecks, external)
	}
	if r.key != domain.ProofKeyTree {
		if r.branch != "" || r.runner != "" {
			return "--branch and --runner apply only with --proof-key tree"
		}
		return ""
	}
	switch {
	case strings.TrimSpace(r.branch) == "":
		return "--proof-key tree needs --branch: the branch the commit is gated for decides its effective policy"
	case strings.TrimSpace(r.runner) == "":
		return "--proof-key tree needs --runner: the runner identity covers the toolchain and environment the probe cannot see"
	case len(splitList(keys)) == 0 && len(r.retired) == 0:
		return "--proof-key tree needs a pinned --key (or --retired-key); a roster read from the checkout under test cannot vouch for reuse onto that checkout"
	case rangeSpec != "":
		return "--proof-key tree verifies a single commit; it does not combine with --range"
	case extraChecks:
		return "--proof-key tree does not combine with --requirements, --container-steps or --min-profile"
	case external:
		return "--proof-key tree reuses only local warden runs; it does not combine with --allow-external or --require-external"
	}
	return ""
}

// refuseEquivalent is refuse for the equivalent key (ADR 0012). It takes no
// branch or runner: the trust is the commit key's, so there is no
// fingerprint to compute.
func (r treeVerifyRequest) refuseEquivalent(keys, rangeSpec string, extraChecks, external bool) string {
	switch {
	case r.branch != "" || r.runner != "":
		return "--branch and --runner apply only with --proof-key tree; an equivalent proof has no fingerprint"
	case len(splitList(keys)) == 0 && len(r.retired) == 0:
		return "--proof-key equivalent needs a pinned --key (or --retired-key); a roster read from the checkout under test cannot vouch for a proof lent to that checkout"
	case rangeSpec != "":
		return "--proof-key equivalent verifies a single commit; it does not combine with --range"
	case extraChecks:
		return "--proof-key equivalent does not combine with --requirements, --container-steps or --min-profile"
	case external:
		return "--proof-key equivalent lends only local warden runs; it does not combine with --allow-external or --require-external"
	}
	return ""
}

// printVerifyTree renders a tree-keyed verdict. A proof reached through
// another commit names that commit, so nobody reads it as the commit's own.
func printVerifyTree(w io.Writer, res service.VerifyResult, key domain.ProofKey, pinned, notePinned bool) {
	reuse := "tree reuse"
	if key == domain.ProofKeyEquivalent {
		reuse = "an equivalent proof"
	}
	if res.Validated && res.ProofKey == domain.ProofKeyTree && res.Record != nil {
		_, _ = fmt.Fprintf(w, "validated %s — proven by %s (tree-scoped proof: identical tree, matching fingerprint; %s, %d steps, chain-intact%s)\n",
			short(res.SHA), short(res.ProvenCommit), res.Record.RunID, len(res.Record.StepsRun), signerNote(res))
		printProvenNote(w, res, notePinned)
		return
	}
	if res.Validated && res.ProofKey == domain.ProofKeyEquivalent && res.Record != nil {
		_, _ = fmt.Fprintf(w, "validated %s — proven by %s (equivalent commit: identical tree and parents, only commit metadata differs; %s, %d steps, chain-intact%s)\n",
			short(res.SHA), short(res.ProvenCommit), res.Record.RunID, len(res.Record.StepsRun), signerNote(res))
		printProvenNote(w, res, notePinned)
		return
	}
	if res.Validated {
		printVerify(w, res, pinned)
		return
	}
	if res.TreeRefusal != "" {
		_, _ = fmt.Fprintf(w, "unverified %s — %s refused: %s; run the checks\n", short(res.SHA), reuse, res.TreeRefusal)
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

// printProvenNote names the note object the verify judged, and where it was
// read: the object store for a pinned one (kiln#239), else refs/notes/warden
// at the moment of the read (#442).
func printProvenNote(w io.Writer, res service.VerifyResult, notePinned bool) {
	if res.ProvenNote == "" {
		return
	}
	from := "refs/notes/warden"
	if notePinned {
		from = "the object store"
	}
	_, _ = fmt.Fprintf(w, "  judged note object %s, read from %s\n", res.ProvenNote, from)
}
