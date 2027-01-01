package service

import (
	"go.klarlabs.de/warden/internal/infrastructure/signing"
	"go.klarlabs.de/warden/internal/infrastructure/userconfig"
)

// UpdateCheck reports whether this user wants to hear of newer releases, and
// the directory the answer is kept in. It is the user's setting, never the
// repository's. A config.yaml that cannot be read, or that holds something
// warden ignored, switches it off unless it sets update_check: what it would
// have said is not known.
func UpdateCheck() (dir string, on bool) {
	dir, err := signing.DefaultDir()
	if err != nil {
		return "", false
	}
	s, err := userconfig.Load(dir)
	if err != nil {
		return "", false
	}
	if s.UpdateCheck != nil {
		return dir, *s.UpdateCheck
	}
	return dir, len(s.Ignored) == 0
}
