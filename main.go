// Command warden is a configurable git commit/push gate installed as native git
// hooks. See the package docs under internal/ for the architecture.
package main

import (
	"fmt"
	"os"

	"go.klarlabs.de/warden/internal/cli"
	"go.klarlabs.de/warden/internal/infrastructure/proc"
)

func main() {
	// Before anything starts a child: a gate step runs repository code, and
	// must not inherit the descriptors whatever started warden left open
	// (#486). If they cannot be listed, say so and go on as before.
	if err := proc.CloseInheritedOnExec(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "warden: cannot mark inherited descriptors close-on-exec (%v); a step may inherit them\n", err)
	}
	os.Exit(cli.Run(os.Args, os.Stdout, os.Stderr))
}
