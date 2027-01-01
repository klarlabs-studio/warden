package git

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// readOnly is set while ReadOnly is in force.
var readOnly atomic.Bool

// readers are the subcommands read-only mode lets run: plumbing that reads
// refs and objects.
var readers = map[string]bool{
	"cat-file": true, "config": true, "for-each-ref": true, "ls-tree": true, "merge-base": true,
	"remote": true, "rev-list": true, "rev-parse": true, "show-ref": true, "symbolic-ref": true,
}

// ReadOnly makes every git this process starts from here on read only, until
// restore is called. Nothing is fetched, also not an object a partial clone
// lacks; the settings with which a read could start a program the
// repository's configuration names are overridden; and a subcommand that is
// not one of the readers is refused.
//
// It works through the environment, which every git inherits, so it also
// covers a call that does not go through this package.
func ReadOnly() (restore func()) {
	settings := [][2]string{
		{"core.fsmonitor", "false"},
		{"core.hooksPath", os.DevNull},
		{"log.showSignature", "false"},
		{"protocol.allow", "never"},
	}
	env := map[string]string{
		"GIT_NO_LAZY_FETCH":   "1",
		"GIT_ALLOW_PROTOCOL":  "", // set and empty: no protocol at all
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_CONFIG_COUNT":    strconv.Itoa(len(settings)),
	}
	for i, s := range settings {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(i)], env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = s[0], s[1]
	}
	var undo []func()
	// keep has restore put name back as it is now.
	keep := func(name string) {
		before, had := os.LookupEnv(name)
		undo = append(undo, func() {
			if had {
				_ = os.Setenv(name, before)
				return
			}
			_ = os.Unsetenv(name)
		})
	}
	// Settings passed in the environment would override the ones above.
	keep("GIT_CONFIG_PARAMETERS")
	_ = os.Unsetenv("GIT_CONFIG_PARAMETERS")
	for name, value := range env {
		keep(name)
		_ = os.Setenv(name, value)
	}
	readOnly.Store(true)
	done := false
	return func() {
		if done {
			return
		}
		done = true
		readOnly.Store(false)
		for _, u := range undo {
			u()
		}
	}
}

// refusedReadOnly is why args may not run while ReadOnly is in force, or nil.
func refusedReadOnly(args []string) error {
	if !readOnly.Load() {
		return nil
	}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" || a == "-C":
			i++
		case strings.HasPrefix(a, "-"):
		case a == "remote" && (i+1 >= len(args) || args[i+1] != "get-url"), !readers[a]:
			return fmt.Errorf("refused in read-only mode: git %s", a)
		default:
			return nil
		}
	}
	return fmt.Errorf("refused in read-only mode: no git subcommand")
}
