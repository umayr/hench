package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// turn is one run of an agent, as the process that owns it sees it.
type turn struct {
	*worker.Worker
	files            worker.TurnFiles
	fresh            bool   // Whether the agent has no session yet.
	version          string // Hench's own, for the agents that ask.
	log, raw, errors *os.File
	// Lines on the agent's standard error that say nothing about the work.
	noise *regexp.Regexp
	// The agent's commands, to end them if it can't. Only watchStop's goroutine looks.
	family proc.Family
	// Why the turn was cut off, or nil when the agent ended it. The context can't tell
	// afterwards: it may be done only since the agent ended.
	cut error

	mu sync.Mutex // Guards the log.
}

// errTooLong is why a turn was stopped that reached its limit.
var errTooLong = errors.New("the turn took too long")

// Supervise runs a turn from start to result. It is the whole life of a
// `hench _run` process; panes and commands only read the files it writes.
func Supervise(dir string, number int, version string) error {
	w, err := worker.Read(dir)
	if err != nil {
		return err
	}
	t, err := openTurn(w, number, version)
	if err != nil {
		return err
	}
	signal.Ignore(syscall.SIGHUP)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if w.Limit != "" {
		limit, err := config.ParseDuration(w.Limit)
		if err != nil {
			return err
		}
		ctx, cancel = context.WithTimeoutCause(ctx, limit, errTooLong)
		defer cancel()
	}

	began := time.Now()
	settings, err := config.Load()
	var r worker.Result
	if err == nil {
		r, err = t.work(ctx, settings)
	}
	if err != nil {
		t.complain("%v", err)
		r = worker.Result{Reason: err.Error()}
	}
	r.DurationMS = time.Since(began).Milliseconds()
	t.judge(&r)
	if err := disk.WriteJSON(t.files.Result, r); err != nil {
		return err
	}
	if err := runOnFinish(settings, w, r); err != nil {
		fmt.Fprintf(t.errors, "hench: on_finish: %v\n", err)
	}
	return nil
}

// openTurn opens the turn's files, and notes that this process runs it.
func openTurn(w *worker.Worker, number int, version string) (*turn, error) {
	t := &turn{Worker: w, files: w.Files(number), version: version}
	t.family.File = t.files.Family
	var err error
	// Opened only once, so a turn can't run twice.
	if t.log, err = os.OpenFile(t.files.Log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
		return nil, err
	}
	if t.raw, err = os.OpenFile(t.files.Raw, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
		return nil, err
	}
	if t.errors, err = os.OpenFile(t.files.Errors, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
		return nil, err
	}
	return t, proc.Record(t.files.Run, os.Getpid())
}

// work completes the brief and has the agent do it. The error is for what kept the agent
// from being run.
func (t *turn) work(ctx context.Context, settings *config.Config) (worker.Result, error) {
	a, err := newAgent(settings, t.Agent)
	if err != nil {
		return worker.Result{}, err
	}
	if err := t.catchUp(); err != nil {
		return worker.Result{}, err
	}
	if err := t.explain(settings); err != nil {
		return worker.Result{}, err
	}
	t.emit(acp.StateUpdate("running", "", nil))
	return a.run(ctx, t), nil
}

// judge says how the turn stands from what the agent made of it and why it was cut off,
// if it was.
func (t *turn) judge(r *worker.Result) {
	// An agent that's cut off may still say that all went well.
	if t.cut != nil {
		r.OK = false
	}
	if r.OK && t.Schema == nil {
		r.Question = questionIn(cmp.Or(r.Last, r.Report))
	}
	switch {
	case errors.Is(t.cut, errTooLong):
		r.State, r.Reason = worker.Failed, "reached its limit of "+t.Limit
	case t.cut != nil:
		r.State, r.Reason = worker.Stopped, "stopped"
	case r.Question != "":
		r.OK, r.State, r.Reason = false, worker.Asking, "needs an answer"
	case r.OK:
		r.State, r.Reason = worker.Finished, "finished"
	default:
		r.State = worker.Failed
	}
	if r.Denied == nil {
		r.Denied = []string{}
	}
}

// catchUp adds the briefs of the turns before that ended without the agent doing or
// saying anything, since it may not have read or kept them. When that's all of them,
// there may be no session to resume, so this turn starts one.
func (t *turn) catchUp() error {
	last := t.Turn - 1
	for last > 0 && !heard(t.Worker, last) {
		last--
	}
	t.fresh = last == 0
	if last == t.Turn-1 {
		return nil
	}
	var briefs []string
	for n := last + 1; n <= t.Turn; n++ {
		text, err := os.ReadFile(t.Worker.Files(n).Brief)
		if err != nil {
			return err
		}
		briefs = append(briefs, strings.TrimSpace(string(text)))
	}
	t.files.Brief += ".all"
	if err := os.WriteFile(t.files.Brief, []byte(strings.Join(briefs, "\n\n")+"\n"), 0o600); err != nil {
		return err
	}
	if !t.fresh {
		return nil
	}
	t.Session = worker.NewSession()
	return t.Save()
}

// heard says whether the agent did or said anything in a turn.
func heard(w *worker.Worker, turn int) bool {
	r, _ := w.Status(turn)
	found := r.OK || r.State == worker.Asking || r.State == worker.Failed && r.Report != ""
	log := transcript.Tail{Path: w.Files(turn).Log}
	log.Each(func(line []byte) {
		var n acp.Notification
		var u acp.Update
		if !found && json.Unmarshal(line, &n) == nil && json.Unmarshal(n.Params.Update, &u) == nil {
			found = strings.HasPrefix(u.Kind, "agent_") || strings.HasPrefix(u.Kind, "tool_call")
		}
	})
	log.Close()
	return found
}

// complain notes a problem of hench's own beside the agent's.
func (t *turn) complain(format string, args ...any) {
	_, _ = t.Write(fmt.Appendf(nil, "hench: "+format+"\n", args...))
}

// Write takes what the agent writes on its standard error, for the view to show.
func (t *turn) Write(data []byte) (int, error) {
	var lines []string
	for line := range strings.SplitSeq(strings.TrimRight(string(data), "\n"), "\n") {
		if t.noise == nil || !t.noise.MatchString(line) {
			lines = append(lines, line)
		}
	}
	if text := strings.Join(lines, "\n"); text != "" {
		t.emit(acp.Update{Kind: "notice", Severity: "warning", Title: text})
	}
	return t.errors.Write(data)
}

func (t *turn) emit(u acp.Update) { t.pass(acp.Raw(u)) }

// pass logs an update as it came, including what hench has no use for.
func (t *turn) pass(data json.RawMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	line := acp.Raw(acp.Notification{JSONRPC: "2.0", Method: "session/update", Params: acp.UpdateParams{SessionID: t.Session, Update: data, Meta: &acp.LogMeta{At: time.Now().UnixMilli()}}})
	_, _ = t.log.Write(append(line, '\n'))
}

// start runs an agent's program in a process group of its own.
func (t *turn) start(cmd *exec.Cmd) error {
	cmd.Dir = t.Cwd
	cmd.Stderr = t
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A command the agent left behind may hold its output open.
	cmd.WaitDelay = 2 * time.Second
	// An agent that updates itself is gone for a moment.
	for deadline := time.Now().Add(5 * time.Second); cmd.Err != nil && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		cmd.Path, cmd.Err = exec.LookPath(cmd.Args[0])
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not run %s in %s: %w", cmd.Args[0], t.Cwd, err)
	}
	return proc.Record(t.files.Agent, cmd.Process.Pid)
}

// watchStop asks for a stop with ask once ctx is done, and kills the agent
// if that takes too long, then whatever it left in its group. Call the result when
// it ended: it gives why ctx was done, if the agent still ran then.
func (t *turn) watchStop(ctx context.Context, cmd *exec.Cmd, ask func()) func() error {
	ended, done := make(chan struct{}), make(chan struct{})
	var cut error
	go func() {
		defer close(done)
		look := time.NewTicker(proc.FamilyEvery)
		defer look.Stop()
		for waiting := true; waiting; {
			select {
			case <-ended:
				return
			case <-look.C:
				t.family.Look(cmd.Process.Pid)
			case <-ctx.Done():
				// Signal 0 only asks. It fails once the agent has been waited for, which
				// may be before ended is closed: its output can stay open a while.
				if cmd.Process.Signal(syscall.Signal(0)) == nil {
					cut = context.Cause(ctx)
				}
				t.family.Look(cmd.Process.Pid)
				waiting = false
			}
		}
		go ask() // The agent may not be reading.
		select {
		case <-ended:
		case <-time.After(worker.AgentPatience):
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}()
	return func() error {
		close(ended)
		<-done
		return cut
	}
}

// stream runs an agent that reads the brief on its input and prints one JSON event
// per line, until it exits. It returns the exit status, empty when that's 0, or why
// it could not run.
func (t *turn) stream(ctx context.Context, cmd *exec.Cmd, stop syscall.Signal, read func(line []byte)) string {
	brief, err := os.Open(t.files.Brief)
	if err != nil {
		t.complain("%v", err)
		return err.Error()
	}
	defer brief.Close()
	lines := &lineWriter{line: func(line []byte) {
		// Pi repeats all of this in message_end.
		if !bytes.HasPrefix(line, []byte(`{"type":"message_update"`)) {
			_, _ = t.raw.Write(append(line, '\n'))
		}
		read(line)
	}}
	cmd.Stdin, cmd.Stdout = brief, lines
	if err := t.start(cmd); err != nil {
		t.complain("%v", err)
		return err.Error()
	}
	ended := t.watchStop(ctx, cmd, func() { _ = cmd.Process.Signal(stop) })
	err = cmd.Wait()
	t.cut = ended()
	lines.flush()
	exit := exitStatus(cmd, err)
	if exit != "" || ctx.Err() != nil {
		t.family.Kill()
	}
	return exit
}

func exitStatus(cmd *exec.Cmd, err error) string {
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return "killed by " + unix.SignalName(status.Signal())
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		return "exit " + strconv.Itoa(code)
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return err.Error()
	}
	return ""
}

// lineWriter calls line for each whole line written to it.
type lineWriter struct {
	line func([]byte)
	rest []byte
}

func (w *lineWriter) Write(data []byte) (int, error) {
	n := len(data)
	for {
		line, more, found := bytes.Cut(data, []byte("\n"))
		if !found {
			w.rest = append(w.rest, data...)
			return n, nil
		}
		w.line(append(w.rest, line...))
		w.rest, data = nil, more
	}
}

func (w *lineWriter) flush() {
	if len(w.rest) > 0 {
		w.line(w.rest)
		w.rest = nil
	}
}

// runOnFinish runs the user's on_finish command.
func runOnFinish(c *config.Config, w *worker.Worker, r worker.Result) error {
	if c.OnFinish == "" {
		return nil
	}
	cmd := exec.Command("/bin/sh", "-c", c.OnFinish)
	cmd.Dir = w.Dir
	cmd.Env = append(os.Environ(), "HENCH_NAME="+w.Name, "HENCH_STATE="+string(r.State),
		"HENCH_REASON="+r.Reason, "HENCH_CWD="+w.Cwd, "HENCH_DIR="+w.Dir)
	return cmd.Run()
}
