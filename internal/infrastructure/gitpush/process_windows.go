package gitpush

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// errParentGone says that a process between git and warden has ended and nothing
// is left of it, so that nobody can see who started it. Windows keeps the number
// of a parent that is gone, and gives it to another process later.
var errParentGone = errors.New("the process that started it has ended")

// goneParent is no process id: Windows' are multiples of four.
const goneParent = 1<<31 - 1

// readProcess also reads a process that has ended, as long as somebody holds a
// handle to it: it has no command line anymore, but still names its parent. Git
// for Windows' shell leaves one behind for every program it starts by exec, and
// for each shell between two others: the program gets a new process, the old one
// ends, and a handle keeps its number from being given away.
func readProcess(pid int) (process, error) {
	if pid == goneParent {
		return process{}, errParentGone
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return process{}, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	started, err := startOf(h)
	if err != nil {
		return process{}, err
	}
	argv, err := commandLine(h)
	if err != nil && !errors.Is(err, windows.STATUS_PROCESS_IS_TERMINATING) {
		return process{}, err
	}
	parent, err := parentOf(h, started)
	return process{parent: parent, argv: argv, started: started}, err
}

// readState reports when a process started, and whether it still runs. An ended
// process can still be opened while somebody holds a handle to it.
func readState(pid int) (started int64, alive bool, err error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) { // no such process
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if started, err = startOf(h); err != nil {
		return 0, false, err
	}
	event, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return 0, false, err
	}
	return started, event == uint32(windows.WAIT_TIMEOUT), nil
}

func startOf(h windows.Handle) (int64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	return created.Nanoseconds(), nil
}

// parentOf returns the process that started h, ended or not, or goneParent when
// nothing is left of it. A process that has the parent's number but started
// later is another one.
func parentOf(h windows.Handle, started int64) (int, error) {
	var info windows.PROCESS_BASIC_INFORMATION
	err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil)
	if err != nil {
		return 0, fmt.Errorf("its parent: %w", err)
	}
	parent := int(info.InheritedFromUniqueProcessId)
	since, alive, err := readState(parent)
	if nothingLeft := !alive && since == 0; err == nil && (nothingLeft || since > started) {
		return goneParent, nil
	}
	return parent, nil // one that cannot be read is an error when its turn comes
}

// commandLine reads the command line as the process got it (Windows 8.1 and
// later), and splits it as a C program does.
func commandLine(h windows.Handle) ([]string, error) {
	const longest = 1 << 17      // a command line has at most 32767 UTF-16 units
	buf := make([]uint64, 1<<10) // aligned for the structure at its start
	for {
		size := uint32(len(buf) * 8)
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), size, &size)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && len(buf)*8 < longest {
			buf = make([]uint64, len(buf)*4)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("its command line: %w", err)
		}
		line := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
		runtime.KeepAlive(buf) // the text is in there too
		if line == "" {
			return nil, nil
		}
		return windows.DecomposeCommandLine(line)
	}
}
