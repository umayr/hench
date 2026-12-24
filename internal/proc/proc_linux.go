package proc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// readProcess reads /proc for one, with its start in ticks since boot.
func readProcess(pid int) (process, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return process{}, false
	}
	// The name before the last bracket can hold anything; the state comes after it.
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" {
		return process{}, false
	}
	parent, _ := strconv.Atoi(fields[1])
	started, _ := strconv.ParseInt(fields[19], 10, 64)
	return process{pid: pid, parent: parent, started: started}, true
}

// StartTime is when a process started, or 0 when there is none.
func StartTime(pid int) int64 {
	p, _ := readProcess(pid)
	return p.started
}

// processes lists them all.
func processes() []process {
	entries, _ := os.ReadDir("/proc")
	var list []process
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			if p, found := readProcess(pid); found {
				list = append(list, p)
			}
		}
	}
	return list
}
