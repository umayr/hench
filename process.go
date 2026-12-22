package main

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"syscall"
	"time"
)

// How often a running agent's commands are noted. Each time is one system call. One
// that starts in the moment before its agent crashes can be missed.
const familyEvery = 500 * time.Millisecond

// process is one that runs, as the kernel lists it.
type process struct {
	pid, parent int
	started     int64
}

// family is the programs an agent started, by pid. Agents put each command in a
// process group of its own, and when an agent dies nothing ties its commands to it,
// so they are noted while it lives.
type family struct {
	members map[int]process
	file    string // Where they are kept, for when hench's own process is killed.
}

func loadFamily(file string) family {
	f := family{members: map[int]process{}}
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
func (f *family) save() {
	if f.file == "" {
		return
	}
	var text strings.Builder
	for pid, p := range f.members {
		fmt.Fprintln(&text, pid, p.started)
	}
	_ = replaceFile(f.file, []byte(text.String()))
}

func (f *family) alive() bool {
	for pid, p := range f.members {
		if startTime(pid) == p.started {
			return true
		}
	}
	return false
}

// look notes what root has started that still runs.
func (f *family) look(root int) {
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

// kill ends those that still run, with what they started since.
func (f *family) kill() {
	if len(f.members) == 0 {
		return
	}
	f.look(-1)
	for pid, p := range f.members {
		if startTime(pid) == p.started {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	// The kernel takes a moment.
	for deadline := time.Now().Add(time.Second); f.alive() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}
