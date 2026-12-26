package cli

import (
	"fmt"
	"io"
	"strings"

	"go.klarlabs.de/warden/internal/domain"
)

// cmdHooks handles `warden hooks enable|disable <hook>`.
func cmdHooks(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 1 && args[0] == "repin" {
		return hooksRepin(args[1:], stdout, stderr)
	}
	pin, keep, args, ok := enableFlags(args)
	if !ok || len(args) != 2 {
		_, _ = fmt.Fprintln(stderr, "usage: warden hooks enable <pre-commit|pre-push> [--pin vX.Y.Z] [--keep-existing]\n       warden hooks disable <pre-commit|pre-push>\n       warden hooks repin [vX.Y.Z]")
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
	if enabled {
		version, err := hookPinFor(pin)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "warden: "+err.Error())
			return 2
		}
		if err := svc.PinHooksTo(version); err != nil {
			return fail(stderr, err)
		}
		if keep {
			svc.KeepExistingHooks()
		}
	}
	if err := svc.SetHook(hook, enabled); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "warden: %s %sd\n", hook, action)
	if enabled {
		writeKeptHooks(stdout, svc)
	}
	return 0
}

// enableFlags takes the flags of `hooks enable <hook>` off args. ok is false
// for a flag that is unknown, lacks its value or follows another action.
func enableFlags(args []string) (pin string, keep bool, rest []string, ok bool) {
	if len(args) < 3 || args[0] != "enable" {
		return "", false, args, true
	}
	for i := 2; i < len(args); i++ {
		switch {
		case args[i] == "--keep-existing":
			keep = true
		case args[i] == "--pin" && i+1 < len(args):
			i++
			pin = args[i]
		default:
			return "", false, args, false
		}
	}
	return pin, keep, args[:2], true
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
		if installed[h] && strings.TrimPrefix(pins[h], "v") != strings.TrimPrefix(running, "v") {
			out = append(out, h)
		}
	}
	return out
}

// hookPinFor is the release a shim installed now pins (#468): the one named
// with --pin, else the running binary when it is a release. A non-release
// build without --pin pins nothing: the error names what to pass.
func hookPinFor(flag string) (string, error) {
	if flag != "" {
		if !domain.IsPinnableRelease(flag) {
			return "", fmt.Errorf("--pin %s is not a release version (vMAJOR.MINOR.PATCH): a hook pins only a released, verifiable warden", flag)
		}
		return flag, nil
	}
	if !isRelease(Version) {
		return "", fmt.Errorf("this warden (%s) is not a release, so a hook cannot pin it: a shim downloads and verifies exactly the pinned release. Pass the release to pin: --pin vX.Y.Z", Version)
	}
	return Version, nil
}

// isRelease says whether the running binary is a release a hook may pin:
// a stamped build of a plain version, not the unstamped literal.
func isRelease(v string) bool {
	return domain.IsPinnableRelease(v)
}

// autoRepins reports whether a run may re-pin a hook pinning pin, running
// running, on its own (#468, owner decision): only when running is a stamped
// release (no prerelease, pseudo-version, +dirty, dev+ or the unstamped
// literal) and strictly newer than pin. Never a downgrade, and never to a
// build no release exists for: a shim downloads and checksum-verifies
// exactly its pin when no warden is on PATH.
//
// The pin must be empty or a release itself (#470): a dev, garbage or
// overflowing pin cannot be ordered, and it may be newer than this release.
func autoRepins(pin, running string) bool {
	return isRelease(running) && (pin == "" || domain.IsReleaseVersion(pin)) && domain.IsNewer(running, pin)
}

// hookPins brings armed hooks up to the running release when autoRepins
// allows it, saying what it changed, and otherwise names the drift and the
// exact command, changing nothing. Best-effort: a shim that cannot be
// rewritten keeps its pin, and the run goes on.
func hookPins(stderr io.Writer, running string) {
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
	for _, h := range repinTargets(installed, pins, running) {
		pin := pins[h]
		if pin == "" {
			pin = "no version"
		}
		if autoRepins(pins[h], running) {
			if err := svc.RepinHook(h, running); err == nil {
				_, _ = fmt.Fprintf(stderr, "warden: hooks re-pinned %s → %s (%s)\n", pin, running, h)
				continue
			}
		}
		switch {
		case !isRelease(running):
			_, _ = fmt.Fprintf(stderr, "warden: the %s hook pins %s, and this is %s; the pin is unchanged (this build is not a release, so it is not pinned; `warden hooks repin vX.Y.Z` pins a release)\n", h, pin, running)
		case domain.IsReleaseVersion(pins[h]) && domain.IsNewer(pins[h], running):
			_, _ = fmt.Fprintf(stderr, "warden: the %s hook pins %s, newer than this warden (%s); the pin is unchanged: upgrade warden to %s or later\n", h, pin, running, pin)
		default:
			_, _ = fmt.Fprintf(stderr, "warden: the %s hook pins %s, and this is %s; the pin is unchanged (`warden hooks repin %s` pins this release)\n", h, pin, running, running)
		}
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
		if !domain.IsPinnableRelease(target) {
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
