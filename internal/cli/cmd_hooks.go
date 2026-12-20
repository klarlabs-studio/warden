package cli

import (
	"fmt"
	"io"

	"go.klarlabs.de/warden/internal/domain"
)

// cmdHooks handles `warden hooks enable|disable <hook>`.
func cmdHooks(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 1 && args[0] == "repin" {
		return hooksRepin(args[1:], stdout, stderr)
	}
	if len(args) != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: warden hooks enable|disable <pre-commit|pre-push>\n       warden hooks repin [vX.Y.Z]")
		return 2
	}
	action := args[0]
	hook, err := domain.ParseHook(args[1])
	if err != nil {
		return fail(stderr, err)
	}

	var enabled bool
	switch action {
	case "enable":
		enabled = true
	case "disable":
		enabled = false
	default:
		_, _ = fmt.Fprintf(stderr, "warden: unknown action %q (want enable, disable or repin)\n", action)
		return 2
	}

	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	if err := svc.SetHook(hook, enabled); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "warden: %s %sd\n", hook, action)
	return 0
}

// repinTargets decides which hooks `warden hooks repin` should rewrite: those
// that are ARMED and whose recorded pin is not the running version.
//
// It is separate from the IO so the one invariant that matters can be tested
// without a repository: repin never arms anything. Repinning is about the
// version a shim records, never about which hooks run, and silently arming a
// hook someone deliberately disabled would be a worse surprise than the
// confusing verb this replaces.
func repinTargets(installed map[domain.Hook]bool, pins map[domain.Hook]string, running string) []domain.Hook {
	var out []domain.Hook
	for _, h := range domain.AllHooks {
		if installed[h] && pins[h] != running {
			out = append(out, h)
		}
	}
	return out
}

// isRelease says whether the running binary is a release a hook may pin:
// a stamped build of a plain version, not the unstamped literal.
func isRelease(v string) bool {
	return v != defaultVersion && domain.IsReleaseVersion(v)
}

// hookPinNotice says, once per run, which armed hooks pin a version other
// than the running one, and how to change that. It never changes a pin
// (#468): a run used to re-pin the shared hooks to whatever was running, so a
// one-off development build silently became the version every later push
// from that clone would download.
func hookPinNotice(stderr io.Writer) {
	svc, err := newService(autoApprover{})
	if err != nil {
		return
	}
	installed, err := svc.InstalledHooks()
	if err != nil {
		return
	}
	pins, err := svc.HookPins()
	if err != nil {
		return
	}
	for _, h := range repinTargets(installed, pins, Version) {
		pin := pins[h]
		if pin == "" {
			pin = "no version"
		}
		how := "`warden hooks repin` pins this release"
		if !isRelease(Version) {
			how = "this build is not a release, so it pins nothing; `warden hooks repin vX.Y.Z` pins a release"
		}
		_, _ = fmt.Fprintf(stderr, "warden: the %s hook pins %s, and this is %s; the pin is unchanged (%s)\n", h, pin, Version, how)
	}
}

// hooksRepin rewrites every armed hook's shim so its pinned version matches the
// binary that is actually running.
//
// #212 §6: status already reported the drift and named `warden hooks enable
// <hook>` as the fix, which is accurate and reads wrong — "enable" describes
// arming, so the remedy for a pin looks like it would change whether the hook
// runs at all. The operation people want has its own name now.
func hooksRepin(args []string, stdout, stderr io.Writer) int {
	target := Version
	switch {
	case len(args) > 1:
		_, _ = fmt.Fprintln(stderr, "usage: warden hooks repin [vX.Y.Z]")
		return 2
	case len(args) == 1:
		target = args[0]
		if !domain.IsReleaseVersion(target) {
			_, _ = fmt.Fprintf(stderr, "warden: %s is not a release version (vMAJOR.MINOR.PATCH): a hook pins only a released, verifiable warden\n", target)
			return 2
		}
	case !isRelease(target):
		_, _ = fmt.Fprintf(stderr, "warden: this warden (%s) is not a release, so the hooks cannot pin it: a shim downloads and verifies exactly the pinned release. Name one: `warden hooks repin vX.Y.Z`\n", target)
		return 2
	}
	svc, err := newService(autoApprover{})
	if err != nil {
		return fail(stderr, err)
	}
	installed, err := svc.InstalledHooks()
	if err != nil {
		return fail(stderr, err)
	}
	pins, _ := svc.HookPins() // diagnostic only; an unreadable pin just repins it

	targets := repinTargets(installed, pins, target)
	for _, h := range targets {
		if err := svc.RepinHook(h, target); err != nil {
			return fail(stderr, err)
		}
		was := pins[h]
		if was == "" {
			was = "unpinned"
		}
		_, _ = fmt.Fprintf(stdout, "warden: repinned %s %s -> %s\n", h, was, target)
	}
	if len(targets) > 0 {
		return 0
	}

	if !anyInstalled(installed) {
		_, _ = fmt.Fprintln(stdout, "warden: no hooks are armed; nothing to repin (`warden hooks enable pre-commit`)")
	} else {
		_, _ = fmt.Fprintf(stdout, "warden: hooks already pin %s\n", target)
	}
	return 0
}

func anyInstalled(installed map[domain.Hook]bool) bool {
	for _, h := range domain.AllHooks {
		if installed[h] {
			return true
		}
	}
	return false
}
