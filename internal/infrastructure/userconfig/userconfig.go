// Package userconfig reads warden's per-user settings (#542): config.yaml in
// warden's per-user config directory, beside the signing key and
// trusted-repos.
//
// These settings belong to the person running warden, never to the
// repository being gated: nothing here is read from a repository, its policy
// or the environment of a push. A repository must not choose, for instance,
// what program wraps its own gate.
package userconfig

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// FileName is the settings file in warden's per-user config directory.
const FileName = "config.yaml"

// Settings are the per-user settings. The zero value is "nothing set".
type Settings struct {
	// PrePushPrefix is a program and its arguments that the pre-push gate's
	// steps wait behind (#542). A list, never a shell string; "<repo>" is
	// its only placeholder. Empty means no prefix.
	PrePushPrefix []string `yaml:"pre_push_prefix"`
	// PrefixCancelExits (pre_push_prefix_cancel_exits) are the prefix's
	// exit statuses that mean the wait was cancelled from the queue's side
	// (#546). Whole numbers 1 to 255. They only change what warden says: no
	// prefix that ends without admitting the gate runs one (#572).
	PrefixCancelExits []int `yaml:"pre_push_prefix_cancel_exits"`
	// History (history) switches the local run history (#562) on or off.
	// Unset leaves it to warden's default.
	History *bool `yaml:"history"`
	// Ignored names what warden did not use, for a notice: an unknown key,
	// which a newer warden may know, or a wrong value that is not about the
	// queue.
	Ignored []string `yaml:"-"`
}

// Load reads the settings in dir. No file is no settings.
//
// A file warden cannot read with certainty (not YAML, a wrong type, a symlink,
// or a file or directory others can write) is an error. MayNameQueue says
// whether that costs the user a queue. An unknown key, or a wrong value of a
// setting that is not about the queue, does not take the rest away: it is
// listed in Settings.Ignored.
func Load(dir string) (Settings, error) {
	path := filepath.Join(dir, FileName)
	fi, err := os.Lstat(path)
	// ENOTDIR: a part of dir is a file, so there is no config.yaml either.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, refuse(path, err, fixUnreadable)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		fix := fixNoFile
		if target, err := os.Stat(path); err == nil && target.Mode().IsRegular() {
			from, to := shellQuote(path), shellQuote(path+".new")
			fix = fmt.Sprintf("put a copy in its place: cp %[1]s %[2]s && chmod go-w %[2]s && mv %[2]s %[1]s", from, to)
		}
		return Settings{}, refuse(path, fmt.Errorf("%s is a symlink", path), fix)
	}
	if !fi.Mode().IsRegular() {
		return Settings{}, refuse(path, fmt.Errorf("%s is not a regular file", path), fixNoFile)
	}
	if fix, err := private(path, fi); err != nil {
		return Settings{}, refuse(path, err, fix)
	}
	di, err := os.Stat(dir)
	if err != nil {
		return Settings{}, refuse(path, err, fixUnreadable)
	}
	if fix, err := private(dir, di); err != nil {
		return Settings{}, refuse(path, err, fix)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, refuse(path, err, fixUnreadable)
	}
	s, err := parse(data)
	if err != nil {
		return Settings{}, refuse(path, fmt.Errorf("%s: %w", path, err), fixContent)
	}
	return s, nil
}

func parse(data []byte) (Settings, error) {
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return Settings{}, err
	}
	var s Settings
	misspelled := ""
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value := keys[key]
		switch key {
		case "pre_push_prefix":
			if err := value.Decode(&s.PrePushPrefix); err != nil {
				return Settings{}, fmt.Errorf("%s: %w", key, err)
			}
		case "pre_push_prefix_cancel_exits":
			if err := value.Decode(&s.PrefixCancelExits); err != nil {
				return Settings{}, fmt.Errorf("%s: %w", key, err)
			}
		case "history":
			if err := value.Decode(&s.History); err != nil {
				s.History = nil
				s.Ignored = append(s.Ignored, "history, which is neither true nor false")
			}
		default:
			s.Ignored = append(s.Ignored, "the unknown key "+key)
			if namesQueue(key) {
				misspelled = key
			}
		}
	}
	if len(s.PrePushPrefix) == 0 && misspelled != "" {
		return Settings{}, fmt.Errorf("unknown key %s; the queue is pre_push_prefix", misspelled)
	}
	if len(s.PrePushPrefix) > 0 && s.PrePushPrefix[0] == "" {
		return Settings{}, errors.New("pre_push_prefix starts with an empty program")
	}
	for _, code := range s.PrefixCancelExits {
		if code < 1 || code > 255 {
			return Settings{}, fmt.Errorf("pre_push_prefix_cancel_exits holds %d; an exit status that means cancelled is 1 to 255", code)
		}
	}
	return s, nil
}

// How to repair a file, for the message that a push stopped.
const (
	fixNoFile     = "put a plain file in its place"
	fixUnreadable = "make the file and its directory readable for you"
	fixContent    = "write the queue as a list, for example pre_push_prefix: [queue-tool, wait, --], and the exits as numbers, for example pre_push_prefix_cancel_exits: [9]"
)

// refusedError is a settings file that cannot be used, and how to repair it.
type refusedError struct {
	err      error
	fix      string
	mayQueue bool
}

func (e *refusedError) Error() string { return e.err.Error() }
func (e *refusedError) Unwrap() error { return e.err }

// MayNameQueue reports whether err, from Load, is about a file that may set a
// queue. Only a file that can be read and says nothing like it is a no.
func MayNameQueue(err error) bool {
	var refused *refusedError
	return errors.As(err, &refused) && refused.mayQueue
}

// Fix says how to repair the file that err, from Load, is about.
func Fix(err error) string {
	var refused *refusedError
	if errors.As(err, &refused) {
		return refused.fix
	}
	return ""
}

// refuse looks into the file once more, only for whether a queue is at stake.
// Nothing it says is used: others may have written it.
func refuse(path string, err error, fix string) error {
	text, ok := peek(path)
	return &refusedError{err: err, fix: fix, mayQueue: !ok || namesQueue(text)}
}

// peekLimit is more than any settings file has.
const peekLimit = 64 << 10

// peek reads a file that was refused. It reads only a small regular file, since
// a pipe or a device could keep the push waiting for ever. What the path leads
// to may change in between, so the open file is looked at too, and opening does
// not wait.
func peek(path string) (text string, ok bool) {
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, peekLimit+1))
	return string(data), err == nil && len(data) <= peekLimit
}

// shellQuote makes s one word of a shell command.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// namesQueue reports whether text could mean pre_push_prefix, also misspelled.
func namesQueue(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "prefix") || strings.Contains(text, "pre_push") || strings.Contains(text, "pre-push")
}
