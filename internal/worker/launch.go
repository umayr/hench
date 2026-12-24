package worker

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/hench/internal/proc"
)

// What a Claude session or a terminal tells its children about itself. A worker
// isn't part of the lead's session, and its hooks mustn't report as the lead's pane.
var (
	notInherited = regexp.MustCompile(`^(CLAUDECODE|CLAUDE_PID|CLAUDE_EFFORT|CLAUDE_CODE_.*|AI_AGENT|REX_BLOCK|OSC7577_TOKEN|HC_TERMINAL_ID|TMUX|TMUX_PANE|HENCH_HEAVY)$`)
	inherited    = regexp.MustCompile(`^CLAUDE_CODE_(USE_|OAUTH_)`)
)

func workerEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !notInherited.MatchString(name) || inherited.MatchString(name) {
			env = append(env, entry)
		}
	}
	return env
}

// Launch starts the process that runs the worker's current turn, whose brief is
// already in place. That process outlives this one.
func (w *Worker) Launch() error {
	// Until its process is recorded, a turn counts as starting for as long as its brief
	// is new. Making the worktree may have taken a while.
	now := time.Now()
	if err := os.Chtimes(w.Files(w.Turn).Brief, now, now); err != nil {
		return err
	}
	if err := w.Save(); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "_run", w.Dir, strconv.Itoa(w.Turn))
	cmd.Dir = w.Dir
	cmd.Env = workerEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = proc.Record(w.Files(w.Turn).Run, cmd.Process.Pid)
	return cmd.Process.Release()
}

// NewSession is a random one, version 4: Claude takes no other session ids.
func NewSession() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // It never fails.
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
