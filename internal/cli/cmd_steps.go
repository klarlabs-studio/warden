package cli

import (
	"fmt"
	"io"

	"go.klarlabs.de/warden/internal/domain"
	"go.klarlabs.de/warden/internal/service"
)

// cmdSteps handles `warden steps list`, grouping the configured steps by hook.
func cmdSteps(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "list" {
		_, _ = fmt.Fprintln(stderr, "usage: warden steps list")
		return 2
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	pre, push, err := svc.StepsList()
	if err != nil {
		return fail(stderr, err)
	}
	printSteps(stdout, "pre-commit", pre, idleSteps(svc, domain.PreCommit))
	printSteps(stdout, "pre-push", push, idleSteps(svc, domain.PrePush))
	return 0
}

// idleSteps are the hook's steps with nothing to run, with the reason. A
// configuration that does not load has already been reported by StepsList.
func idleSteps(svc *service.Service, hook domain.Hook) map[domain.StepName]string {
	idle, err := svc.IdleSteps(hook)
	if err != nil {
		return nil
	}
	return idle
}

func printSteps(w io.Writer, hook string, steps []domain.StepName, idle map[domain.StepName]string) {
	_, _ = fmt.Fprintf(w, "%s:\n", hook)
	for _, s := range steps {
		kind := "custom"
		if s.IsBuiltin() {
			kind = "built-in"
		}
		if reason := idle[s]; reason != "" {
			kind += "; " + reason
		}
		_, _ = fmt.Fprintf(w, "  %-14s (%s)\n", s, kind)
	}
}
