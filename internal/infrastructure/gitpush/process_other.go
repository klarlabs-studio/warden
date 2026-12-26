//go:build !linux && !darwin

package gitpush

import "errors"

func readProcess(int) (process, error) {
	return process{}, errors.ErrUnsupported
}
