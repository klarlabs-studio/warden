package gitpush

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func readProcess(pid int) (process, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	line, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return process{}, err
	}
	st, err := readStat(pid)
	if err != nil {
		return process{}, err
	}
	return process{parent: st.parent, started: st.started, argv: strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")}, nil
}

// readState reports when a process started, and whether it still runs. One that
// ended and was not waited for yet is over.
func readState(pid int) (started int64, alive bool, err error) {
	st, err := readStat(pid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return st.started, st.state != "Z" && st.state != "X", nil
}

type stat struct {
	state   string
	parent  int
	started int64
}

func readStat(pid int) (stat, error) {
	file := "/proc/" + strconv.Itoa(pid) + "/stat"
	data, err := os.ReadFile(file)
	if err != nil {
		return stat{}, err
	}
	// "pid (name) state ppid ... starttime ...", the start being field 22: the
	// name may hold spaces and brackets.
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	if len(fields) < 20 {
		return stat{}, fmt.Errorf("unexpected %s", file)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return stat{}, fmt.Errorf("unexpected %s: %w", file, err)
	}
	started, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return stat{}, fmt.Errorf("unexpected %s: %w", file, err)
	}
	return stat{state: fields[0], parent: parent, started: started}, nil
}
