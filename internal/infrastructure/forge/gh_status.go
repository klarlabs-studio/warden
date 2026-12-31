package forge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// maxStatusDescription is GitHub's limit on a status description. Over it, the
// API truncates silently — and a step list grows without bound, so warden
// clips deliberately rather than letting the surface decide what to drop.
const maxStatusDescription = 140

// clip shortens s to at most limit bytes, ending in an ellipsis when it had to
// cut. It drops whole runes: slicing a byte at a time would leave a truncated
// UTF-8 sequence, which the API rejects rather than trims.
func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const ellipsis = "…"
	out := []rune(s)
	for len(out) > 0 && len(string(out))+len(ellipsis) > limit {
		out = out[:len(out)-1]
	}
	return string(out) + ellipsis
}

// StatusUpdate is one commit status to publish.
type StatusUpdate struct {
	// Repo names the repository explicitly. Nil leaves it to gh's
	// {owner}/{repo}, as the gate run has always posted.
	Repo *domain.ForgeRepo
	// SHA is the commit the status attaches to. Must be the PR head for
	// branch protection to see it.
	SHA string
	// State is one of GitHub's success / failure / error / pending.
	State string
	// Context is the check name protection matches on.
	Context string
	// Description is the one line shown beside the check.
	Description string
	// TargetURL is optional; GitHub links the check name to it.
	TargetURL string
}

// PublishStatus posts a commit status through gh.
//
// This is how a gate that ran on a laptop reports to a repository whose
// Actions cannot run. It publishes only what this machine actually did — the
// signed note remains the evidence; a status is a pointer to it that branch
// protection can read.
//
// The gh CLI resolves the repository from the working directory and carries
// its own auth, so warden holds no token.
func (g *GH) PublishStatus(ctx context.Context, sha, state, statusContext, description string) error {
	return g.publish(ctx, StatusUpdate{SHA: sha, State: state, Context: statusContext, Description: description})
}

// publish is the full-fidelity form; PublishStatus is the port's narrower one.
func (g *GH) publish(ctx context.Context, s StatusUpdate) error {
	if s.SHA == "" {
		return errors.New("publish status: no commit")
	}
	if s.State == "" {
		return errors.New("publish status: no state")
	}

	desc := clip(s.Description, maxStatusDescription)

	args := []string{"api", "-X", "POST", "repos/{owner}/{repo}/statuses/" + s.SHA}
	if s.Repo != nil {
		args = []string{"api", "--hostname", s.Repo.Host, "-X", "POST", "repos/" + s.Repo.Slug() + "/statuses/" + s.SHA}
	}
	args = append(args,
		"-f", "state="+s.State,
		"-f", "context="+s.Context,
		"-f", "description="+desc,
	)
	if s.TargetURL != "" {
		args = append(args, "-f", "target_url="+s.TargetURL)
	}
	// Both streams: gh's "(HTTP 422)", which decides what the failure means,
	// is on stderr, and the API's own explanation on stdout.
	out, said, err := g.runSplit(ctx, args...)
	return statusPostError(strings.TrimSpace(strings.TrimSpace(out)+"\n"+said), err)
}

// httpStatus is gh's own report of the HTTP answer it got: "(HTTP 422)".
var httpStatus = regexp.MustCompile(`\(HTTP (\d{3})\)`)

// statusPostError is err with gh's words, and marked domain.ErrForgeRejected
// only when gh reports a definite 4xx answer: then the status did not land.
// A 5xx, a lost connection or a killed gh leaves it open.
func statusPostError(out string, err error) error {
	if err == nil {
		return nil
	}
	if m := httpStatus.FindAllStringSubmatch(out, -1); len(m) > 0 {
		if code, _ := strconv.Atoi(m[len(m)-1][1]); code >= 400 && code < 500 {
			return fmt.Errorf("%w (HTTP %d): %s", domain.ErrForgeRejected, code, out)
		}
	}
	if out != "" {
		return fmt.Errorf("%w: %s", err, out)
	}
	return err
}

// PublishStatusTo posts a commit status to repo, named explicitly: host and
// owner/name, never gh's {owner}/{repo}, which gh resolves from its own
// default and the checkout's remotes and which can name another repository
// in a fork checkout (ADR 0015 §2.2). gh carries its own auth for that host.
func (g *GH) PublishStatusTo(ctx context.Context, repo domain.ForgeRepo, sha, state, statusContext, description string) error {
	if repo.Host == "" || repo.Owner == "" || repo.Name == "" {
		return errors.New("publish status: no repository")
	}
	return g.publish(ctx, StatusUpdate{Repo: &repo, SHA: sha, State: state, Context: statusContext, Description: description})
}
