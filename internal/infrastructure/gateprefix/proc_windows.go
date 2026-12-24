//go:build windows

package gateprefix

import (
	"os"
	"os/exec"
)

// ownGroup has no process group to make on Windows; a cancel ends the
// prefix itself.
func ownGroup(*exec.Cmd) {}

// killGroup ends the prefix.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// ownedByMe: the ready directory is the user's own temporary directory,
// which other users cannot write on Windows.
func ownedByMe(os.FileInfo) bool { return true }

// signalOf: no signals on Windows.
func signalOf(*exec.ExitError) (string, bool) { return "", false }
