package main

import (
	"bytes"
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
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// How long an agent gets to stop on its own before it's killed.
const agentPatience = 10 * time.Second

// agent is a kind of coding agent: how to run a turn with it.
type agent interface {
	// prepare fills in the worker's model, and refuses what the agent can't do.
	prepare(w *worker) error
	// run does one turn and says how it ended.
	run(t *turn) result
}

// turn is one run of an agent, as the process that owns it sees it.
type turn struct {
	*worker
	files            turnFiles
	log, raw, errors *os.File
	// Closed when someone asks the turn to stop.
	stop chan struct{}
	// Whether that was because it took too long.
	tooLong atomic.Bool
	// Lines on the agent's standard error that say nothing about the work.
	noise *regexp.Regexp
	// The agent's commands, to end them if it can't. Only watchStop's goroutine looks.
	family family

	mu sync.Mutex // Guards the log.
}

// superviseTurn runs a turn from start to result. It is the whole life of a
// `hench _run` process; panes and commands only read the files it writes.
func superviseTurn(dir string, number int) error {
	w, err := readWorker(dir)
	if err != nil {
		return err
	}
	t := &turn{worker: w, files: w.files(number), stop: make(chan struct{})}
	t.family.file = t.files.family
	// Opened only once, so a turn can't run twice.
	if t.log, err = os.OpenFile(t.files.log, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
		return err
	}
	for file, open := range map[string]**os.File{t.files.raw: &t.raw, t.files.errors: &t.errors} {
		if *open, err = os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
			return err
		}
	}
	if err := recordProcess(t.files.run, os.Getpid()); err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	signal.Ignore(syscall.SIGHUP)
	var limit <-chan time.Time
	if w.Limit != "" {
		allowed, err := parseDuration(w.Limit)
		if err != nil {
			return err
		}
		limit = time.After(allowed)
	}
	go func() {
		select {
		case <-signals:
		case <-limit:
			t.tooLong.Store(true)
		}
		close(t.stop)
	}()

	began := time.Now()
	config, err := loadConfig()
	var r result
	if err == nil {
		var a agent
		if a, err = config.agent(w.Agent); err == nil {
			err = t.catchUp()
		}
		if err == nil {
			err = t.explain()
		}
		if err == nil {
			t.emit(stateUpdate("running", "", nil))
			r = a.run(t)
		}
	}
	if err != nil {
		t.complain("%v", err)
		r = result{Reason: err.Error()}
	}
	r.DurationMS = time.Since(began).Milliseconds()
	if r.OK && t.Schema == nil {
		r.Question = questionIn(r.Report)
	}
	switch {
	case r.Question != "":
		r.OK, r.State, r.Reason = false, "asking", "needs an answer"
	case r.OK:
		r.State, r.Reason = "finished", "finished"
	case t.tooLong.Load():
		r.State, r.Reason = "failed", "reached its limit of "+w.Limit
	case t.stopped():
		r.State, r.Reason = "stopped", "stopped"
	default:
		r.State = "failed"
	}
	if r.Denied == nil {
		r.Denied = []string{}
	}
	if err := writeJSON(t.files.result, r); err != nil {
		return err
	}
	if err := config.finished(w, r); err != nil {
		fmt.Fprintf(t.errors, "hench: on_finish: %v\n", err)
	}
	return nil
}

// catchUp adds the briefs of the turns before that ended without the agent doing or
// saying anything, since it may not have read or kept them. When that's all of them,
// there may be no session to resume, so this turn starts one.
func (t *turn) catchUp() error {
	last := t.Turn - 1
	for last > 0 && !t.heard(last) {
		last--
	}
	t.fresh = last == 0
	if last == t.Turn-1 {
		return nil
	}
	var briefs []string
	for n := last + 1; n <= t.Turn; n++ {
		text, err := os.ReadFile(t.worker.files(n).brief)
		if err != nil {
			return err
		}
		briefs = append(briefs, strings.TrimSpace(string(text)))
	}
	t.files.brief += ".all"
	if err := os.WriteFile(t.files.brief, []byte(strings.Join(briefs, "\n\n")+"\n"), 0o600); err != nil {
		return err
	}
	if !t.fresh {
		return nil
	}
	t.Session = uuid()
	return t.save()
}

// heard says whether the agent did or said anything in a turn.
func (w *worker) heard(turn int) bool {
	r, _ := w.status(turn)
	heard := r.OK || r.State == "asking" || r.State == "failed" && r.Report != ""
	log := tail{path: w.files(turn).log}
	log.each(func(line []byte) {
		var n notification
		var u update
		if !heard && json.Unmarshal(line, &n) == nil && json.Unmarshal(n.Params.Update, &u) == nil {
			heard = strings.HasPrefix(u.Kind, "agent_") || strings.HasPrefix(u.Kind, "tool_call")
		}
	})
	_ = log.file.Close()
	return heard
}

func (t *turn) stopped() bool {
	select {
	case <-t.stop:
		return true
	default:
		return false
	}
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
		t.emit(update{Kind: "notice", Severity: "warning", Title: text})
	}
	return t.errors.Write(data)
}

func (t *turn) emit(u update) { t.pass(raw(u)) }

// pass logs an update as it came, including what hench has no use for.
func (t *turn) pass(data json.RawMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	line := raw(notification{"2.0", "session/update", updateParams{t.Session, data, &logMeta{time.Now().UnixMilli()}}})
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
	return recordProcess(t.files.agent, cmd.Process.Pid)
}

// watchStop asks for a stop with ask once someone wants one, and kills the agent
// if that takes too long, then whatever it left in its group. Call the result when
// it ended.
func (t *turn) watchStop(cmd *exec.Cmd, ask func()) func() {
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		look := time.NewTicker(familyEvery)
		defer look.Stop()
		for waiting := true; waiting; {
			select {
			case <-ended:
				return
			case <-look.C:
				t.family.look(cmd.Process.Pid)
			case <-t.stop:
				t.family.look(cmd.Process.Pid)
				waiting = false
			}
		}
		go ask() // The agent may not be reading.
		select {
		case <-ended:
		case <-time.After(agentPatience):
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}()
	return func() {
		close(ended)
		<-done
	}
}

// stream runs an agent that reads the brief on its input and prints one JSON event
// per line, until it exits. It returns the exit status, empty when that's 0, or why
// it could not run.
func (t *turn) stream(cmd *exec.Cmd, stop syscall.Signal, read func(line []byte)) string {
	brief, err := os.Open(t.files.brief)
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
	ended := t.watchStop(cmd, func() { _ = cmd.Process.Signal(stop) })
	err = cmd.Wait()
	ended()
	lines.flush()
	exit := exitStatus(cmd, err)
	if exit != "" || t.stopped() {
		t.family.kill()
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

// launch starts the process that runs the worker's current turn, whose brief is
// already in place. That process outlives this one.
func (w *worker) launch() error {
	// Until its process is recorded, a turn counts as starting for as long as its brief
	// is new. Making the worktree may have taken a while.
	now := time.Now()
	if err := os.Chtimes(w.files(w.Turn).brief, now, now); err != nil {
		return err
	}
	if err := w.save(); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "_run", w.dir, strconv.Itoa(w.Turn))
	cmd.Dir = w.dir
	cmd.Env = workerEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = recordProcess(w.files(w.Turn).run, cmd.Process.Pid)
	return cmd.Process.Release()
}
