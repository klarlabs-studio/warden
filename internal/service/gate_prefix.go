package service

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.klarlabs.de/warden/internal/application"
	"go.klarlabs.de/warden/internal/infrastructure/gateprefix"
	"go.klarlabs.de/warden/internal/infrastructure/signing"
	"go.klarlabs.de/warden/internal/infrastructure/userconfig"
)

// gateQueue is the user's gate prefix (#542), read from warden's per-user
// config directory and never from the repository, or nil when none is set.
func gateQueue() application.GateQueue {
	dir, err := signing.DefaultDir()
	if err != nil {
		return nil // no user config directory, so no setting
	}
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	return gateQueueFor(dir, exe, os.Getenv("WARDEN_HOOK") != "", os.Stderr)
}

// gateQueueFor is gateQueue for a given config directory and warden
// executable. A setting that may name a queue and cannot be used admits no
// gate (#577): the user set it up so that gates do not start all at once. One
// that names none has no queue to lose; what is wrong with it is a notice.
//
// Two wardens get no prefix at all, and nothing is said:
//   - one started inside a gate's step (insideStep: WARDEN_HOOK is set, as
//     for every shell step), such as a test suite that runs warden. Its gate
//     is part of one that already holds a slot, and waiting behind the same
//     queue could wait forever. The variable can only turn the prefix off.
//   - a Go test binary, which given `hold --ready FILE` would ignore the
//     arguments and run its whole test suite.
func gateQueueFor(configDir, exe string, insideStep bool, out io.Writer) application.GateQueue {
	if insideStep || isGoTestBinary(exe) {
		return nil
	}
	setting := filepath.Join(configDir, userconfig.FileName)
	s, err := userconfig.Load(configDir)
	switch {
	case userconfig.MayNameQueue(err):
		return gateprefix.Unusable{Reason: err.Error(), Fix: userconfig.Fix(err), Setting: setting}
	case err != nil:
		return gateprefix.Noted{Text: "user settings not used (" + err.Error() + ")"}
	case len(s.PrePushPrefix) > 0 && exe == "":
		return gateprefix.Unusable{Reason: "warden cannot find its own executable to hold the slot", Fix: "start warden by its full path", Setting: setting}
	}
	var queue application.GateQueue
	if len(s.PrePushPrefix) > 0 {
		queue = &gateprefix.Prefix{Args: s.PrePushPrefix, Helper: []string{exe}, Output: out, CancelExits: s.PrefixCancelExits, Setting: setting}
	}
	if len(s.Ignored) > 0 {
		return gateprefix.Noted{Queue: queue, Text: "ignored in " + setting + ": " + strings.Join(s.Ignored, ", ")}
	}
	return queue
}

// isGoTestBinary reports whether exe is a binary `go test` built.
func isGoTestBinary(exe string) bool {
	base := strings.TrimSuffix(filepath.Base(exe), ".exe")
	return strings.HasSuffix(base, ".test")
}
