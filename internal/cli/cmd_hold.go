package cli

import (
	"fmt"
	"io"
	"os"
)

const holdUsage = "usage: warden hold --ready FILE"

// cmdHold is the helper a gate prefix runs (#542): warden starts
// `prefix… warden hold --ready FILE`, so this runs only once the prefix lets
// its command go. It says so by creating FILE, then holds the prefix's slot
// until its stdin closes, which warden does once the gate's steps are over.
// It never runs the gate.
//
// FILE is created new (O_EXCL) and private: anything already there, a
// symlink included, is never written over or through. hold then fails, the
// prefix fails with it, and warden runs the gate without the prefix.
func cmdHold(args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "--ready" || args[1] == "" {
		_, _ = fmt.Fprintln(stderr, holdUsage)
		return 2
	}
	f, err := os.OpenFile(args[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warden: hold: %v\n", err)
		return 1
	}
	if err := f.Close(); err != nil {
		_, _ = fmt.Fprintf(stderr, "warden: hold: %v\n", err)
		return 1
	}
	// Until EOF: the gate is running. A read error is the same signal.
	_, _ = io.Copy(io.Discard, stdin)
	return 0
}
