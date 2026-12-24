package proc

import (
	"os"

	"golang.org/x/sys/unix"
)

const zombie = 5 // SZOMB in sys/proc.h

// StartTime is when a process started, or 0 when there is none. A system call, not
// `ps`: macOS checks every program that starts, which adds up when many wait.
func StartTime(pid int) int64 {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid || info.Proc.P_stat == zombie {
		return 0
	}
	return info.Proc.P_starttime.Nano()
}

// processes lists the user's.
func processes() []process {
	all, _ := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	list := make([]process, 0, len(all))
	for i := range all {
		p := &all[i]
		if p.Proc.P_stat != zombie {
			list = append(list, process{pid: int(p.Proc.P_pid), parent: int(p.Eproc.Ppid), started: p.Proc.P_starttime.Nano()})
		}
	}
	return list
}
