package gitpush

import (
	"encoding/binary"
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

func readProcess(pid int) (process, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return process{}, err
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return process{}, err
	}
	argv, err := procArgs(raw)
	return process{parent: int(info.Eproc.Ppid), argv: argv, started: startOf(info)}, err
}

// zombie is a process that ended and was not waited for yet (SZOMB).
const zombie = 5

// readState reports when a process started, and whether it still runs. The
// kernel answers a question about a process that does not exist with nothing,
// which SysctlKinfoProc returns as EIO.
func readState(pid int) (started int64, alive bool, err error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return startOf(info), info.Proc.P_stat != zombie, nil
}

func startOf(info *unix.KinfoProc) int64 {
	return info.Proc.P_starttime.Nano()
}

// procArgs reads kern.procargs2: the number of arguments, the path of the
// program, padding, and then the arguments, each ended by a zero byte.
func procArgs(raw []byte) ([]string, error) {
	errFormat := errors.New("unexpected kern.procargs2")
	if len(raw) < 4 {
		return nil, errFormat
	}
	count := int(binary.NativeEndian.Uint32(raw))
	_, rest, ok := strings.Cut(string(raw[4:]), "\x00")
	if !ok || count < 1 {
		return nil, errFormat
	}
	argv := strings.SplitN(strings.TrimLeft(rest, "\x00"), "\x00", count+1)
	if len(argv) <= count {
		return nil, errFormat
	}
	return argv[:count], nil
}
