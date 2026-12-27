//go:build !linux && !darwin && !windows

package gitpush

import "errors"

func readProcess(int) (process, error) {
	return process{}, errors.ErrUnsupported
}

func readState(int) (started int64, alive bool, err error) {
	return 0, false, errors.ErrUnsupported
}
