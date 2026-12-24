// Package proc follows processes that may outlive the ones that started them.
package proc

import (
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/hench/internal/disk"
)

// How often a running agent's commands are noted. Each time is one system call. One
// that starts in the moment before its agent crashes can be missed.
const FamilyEvery = 500 * time.Millisecond

// process is one that runs, as the kernel lists it.
type process struct {
	pid, parent int
	started     int64
}

// Family is the programs an agent started, by pid. Agents put each command in a
// process group of its own, and when an agent dies nothing ties its commands to it,
// so they are noted while it lives.
type Family struct {
	members map[int]process
	File    string // Where they are kept, for when hench's own process is killed.
}

// LoadFamily reads the family that was noted in a file, which may be of an earlier process.
func LoadFamily(file string) Family {
	f := Family{members: map[int]process{}}
	data, _ := os.ReadFile(file)
	for line := range strings.Lines(string(data)) {
		var p process
		if _, err := fmt.Sscan(line, &p.pid, &p.started); err == nil {
			f.members[p.pid] = p
		}
	}
	return f
}

// save writes them down, in full or not at all.
func (f *Family) save() {
	if f.File == "" {
		return
	}
	var text strings.Builder
	for pid, p := range f.members {
		fmt.Fprintln(&text, pid, p.started)
	}
	_ = disk.Replace(f.File, []byte(text.String()))
}

// Alive says whether any of them still runs.
func (f *Family) Alive() bool {
	for pid, p := range f.members {
		if StartTime(pid) == p.started {
			return true
		}
	}
	return false
}

// Look notes what root has started that still runs.
func (f *Family) Look(root int) {
	known := map[int]process{}
	all := processes()
	for _, p := range all {
		if f.members[p.pid].started == p.started {
			known[p.pid] = p
		}
	}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			_, parent := known[p.parent]
			if _, found := known[p.pid]; !found && (parent || p.parent == root) {
				known[p.pid] = p
				grew = true
			}
		}
	}
	same := func(a, b process) bool { return a.started == b.started }
	if changed := !maps.EqualFunc(known, f.members, same); changed {
		f.members = known
		f.save()
	}
}

// Kill ends those that still run, with what they started since.
func (f *Family) Kill() {
	if len(f.members) == 0 {
		return
	}
	f.Look(-1)
	for pid, p := range f.members {
		if StartTime(pid) == p.started {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	// The kernel takes a moment.
	for deadline := time.Now().Add(time.Second); f.Alive() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}

// Record notes which process does a job. A pid and a start time are never
// reused together.
func Record(file string, pid int) error {
	return disk.Replace(file, fmt.Appendf(nil, "%d %d\n", pid, StartTime(pid)))
}

// Recorded is the pid in a file written by recordProcess, or 0 when that
// process is gone.
func Recorded(file string) int {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0
	}
	first, second, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	pid, _ := strconv.Atoi(first)
	started, _ := strconv.ParseInt(second, 10, 64)
	if pid <= 0 || started == 0 || StartTime(pid) != started {
		return 0
	}
	return pid
}

// Quote makes text one word for the shell.
func Quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}
