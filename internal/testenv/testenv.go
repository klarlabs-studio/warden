// Package testenv holds process-wide test setup shared by package TestMains.
package testenv

import (
	"os"
	"strconv"
	"testing"
)

// RunWithScratchConfigDir runs m with warden's config dir (WARDEN_CONFIG_DIR)
// pointed at a fresh scratch directory, removed afterwards, and returns the
// exit code for os.Exit. A test run must not read the developer's own config
// dir, or write to it: the signing key and the machine id are created there on
// first use, and a test that reads a real key, roster or trust store passes or
// fails by whose machine it runs on. A WARDEN_CONFIG_DIR already set is kept,
// and tests that care about the directory set their own with t.Setenv.
//
// It also names the branch of every new repository (NameDefaultBranch).
func RunWithScratchConfigDir(m *testing.M) int {
	NameDefaultBranch()
	if os.Getenv("WARDEN_CONFIG_DIR") != "" {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "warden-config-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Setenv("WARDEN_CONFIG_DIR", dir); err != nil {
		panic(err)
	}
	return m.Run()
}

// NameDefaultBranch makes main the branch of every `git init` that this process
// and its children run, whatever init.defaultBranch the machine has. Left to
// the machine, a test that goes back to main passes on one and fails on another.
func NameDefaultBranch() {
	// git reads GIT_CONFIG_KEY_<n> for n below GIT_CONFIG_COUNT, and the last
	// value wins, so settings that are there already stay.
	n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil {
		n = 0
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_KEY_" + strconv.Itoa(n):   "init.defaultBranch",
		"GIT_CONFIG_VALUE_" + strconv.Itoa(n): "main",
		"GIT_CONFIG_COUNT":                    strconv.Itoa(n + 1),
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
}
