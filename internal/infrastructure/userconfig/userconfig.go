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
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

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
	// (#546): then no gate runs and the push fails, as a cancelled push does.
	// Whole numbers 1 to 255. Unset, every prefix failure runs the gate
	// without it.
	PrefixCancelExits []int `yaml:"pre_push_prefix_cancel_exits"`
	// History (history) switches the local run history (#562) on or off.
	// Unset leaves it to warden's default.
	History *bool `yaml:"history"`
}

// Load reads the settings in dir. No file is no settings. A file warden cannot
// read with certainty (not YAML, an unknown key, a wrong type, a symlink, or
// a file or directory others can write) is an error: the caller acts as if
// nothing were set and says why.
func Load(dir string) (Settings, error) {
	path := filepath.Join(dir, FileName)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, err
	}
	if !fi.Mode().IsRegular() {
		return Settings{}, fmt.Errorf("%s is not a regular file", path)
	}
	if err := private(path, fi); err != nil {
		return Settings{}, err
	}
	di, err := os.Stat(dir)
	if err != nil {
		return Settings{}, err
	}
	if err := private(dir, di); err != nil {
		return Settings{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil && !errors.Is(err, io.EOF) {
		return Settings{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(s.PrePushPrefix) > 0 && s.PrePushPrefix[0] == "" {
		return Settings{}, fmt.Errorf("%s: pre_push_prefix starts with an empty program", path)
	}
	for _, code := range s.PrefixCancelExits {
		if code < 1 || code > 255 {
			return Settings{}, fmt.Errorf("%s: pre_push_prefix_cancel_exits holds %d; an exit status that means cancelled is 1 to 255", path, code)
		}
	}
	return s, nil
}
