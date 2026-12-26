package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/infrastructure/existinghook"
	"go.klarlabs.de/warden/internal/infrastructure/hooks"
	"go.klarlabs.de/warden/internal/service"
)

// existingHook runs the hook a repository had before warden, as the shim
// names it (#559).
type existingHook struct {
	hook existinghook.Hook
	// refs is what git wrote to the pre-push hook: one line per ref.
	refs string
	repo interface {
		PushURL(remote string) (string, error)
	}
}

// newExistingHook is the hook opts names, or nil when it names none.
func newExistingHook(hook domain.Hook, opts runOptions, stdout, stderr io.Writer) (*existingHook, error) {
	if opts.existingHook == "" {
		return nil, nil
	}
	path, err := filepath.Abs(opts.existingHook)
	if err != nil {
		return nil, err
	}
	if err := existinghook.Check(path); err != nil {
		return nil, fmt.Errorf("the existing %s hook cannot run, so the %s is stopped: %w", hook, strings.TrimPrefix(string(hook), "pre-"), err)
	}
	return &existingHook{hook: existinghook.Hook{
		Name: hook, Path: path, Args: opts.hookArgs, Env: os.Environ(), Stdout: stdout, Stderr: stderr,
	}}, nil
}

// run runs the hook outside a gate, where nothing else listens for an
// interrupt.
func (e *existingHook) run(stdin string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return e.hook.Run(ctx, stdin)
}

// beforePush runs the hook for the push that follows a passed gate. For git's
// push it gets what git gave. For warden's own push it gets the remote and
// the one ref that push updates, with the commit it really sends.
func (e *existingHook) beforePush(ctx context.Context, push *application.OwnPush) error {
	if push == nil {
		return e.hook.Run(ctx, e.refs)
	}
	url, err := e.repo.PushURL(push.Remote)
	if err != nil {
		return fmt.Errorf("the existing %s hook was not run, the push URL is not known: %w", e.hook.Name, err)
	}
	h := e.hook
	h.Args = []string{push.Remote, url}
	return h.Run(ctx, ownPushRefs(e.refs, push))
}

// ownPushRefs is the ref line git would write for warden's push: git's own
// line for that branch with the commit replaced, or, for a branch git named no
// line for, one with an unknown old value.
func ownPushRefs(refs string, push *application.OwnPush) string {
	ref := "refs/heads/" + push.Branch
	for line := range strings.Lines(refs) {
		if f := strings.Fields(line); len(f) == 4 && f[2] == ref {
			return fmt.Sprintf("%s %s %s %s\n", f[0], push.Commit, f[2], f[3])
		}
	}
	return fmt.Sprintf("%s %s %s %s\n", ref, push.Commit, ref, strings.Repeat("0", len(push.Commit)))
}

// keptLine says what becomes of the hook that was here before warden, or ""
// when there is none.
func keptLine(h domain.Hook, k hooks.Kept) string {
	switch k {
	case hooks.KeptRuns:
		if h == domain.PreCommit {
			return "the existing hook runs first, then warden"
		}
		return "warden runs first, then the existing hook"
	case hooks.KeptIgnored:
		return fmt.Sprintf("the existing hook is NOT run (an older warden wrote this one): `warden hooks enable %s`", h)
	case hooks.KeptMissing:
		return "the existing hook is missing, so every run stops: `warden hooks disable " + string(h) + "` says what to do"
	}
	return ""
}

func writeKeptHooks(w io.Writer, svc *service.Service) {
	kept, err := svc.KeptHooks()
	if err != nil {
		return
	}
	for _, h := range domain.AllHooks {
		if line := keptLine(h, kept[h]); line != "" {
			_, _ = fmt.Fprintf(w, "%s: %s.\n", h, line)
		}
	}
}
