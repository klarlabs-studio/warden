//go:build !unix

package existinghook

import (
	"os"
	"os/exec"
)

// allowed accepts any regular file: mode bits name neither an owner nor other
// writers here.
func allowed(string, os.FileInfo) error { return nil }

// command runs the hook through the shell git for Windows brings, because a
// script cannot be started by itself here.
func command(path string, args []string) *exec.Cmd {
	return exec.Command("sh", append([]string{path}, args...)...)
}

// group ends the hook's own process only.
func group(cmd *exec.Cmd) func(kill, ended bool) {
	return func(bool, bool) { _ = cmd.Process.Kill() }
}
