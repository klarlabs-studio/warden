package gitpush

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

func readProcess(pid int) (process, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	line, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return process{}, err
	}
	stat, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return process{}, err
	}
	// "pid (name) state ppid ...": the name may hold spaces and brackets.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 2 {
		return process{}, fmt.Errorf("unexpected %s/stat", dir)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return process{}, fmt.Errorf("unexpected %s/stat: %w", dir, err)
	}
	return process{parent: parent, argv: strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")}, nil
}
