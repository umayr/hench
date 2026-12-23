package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// worker is one agent session and the folder that holds everything about it. Each
// start or resume is a turn, with its own numbered files.
type worker struct {
	Name    string          `json:"name"`
	Agent   string          `json:"agent"`
	Model   string          `json:"model,omitempty"`
	Effort  string          `json:"effort,omitempty"`
	Cwd     string          `json:"cwd"`
	Light   bool            `json:"light,omitempty"`
	Schema  json.RawMessage `json:"schema,omitempty"`
	Session string          `json:"session"`
	Turn    int             `json:"turn"`
	Limit   string          `json:"limit,omitempty"` // How long a turn may take.
	// The folder and branch hench made for it, with --worktree.
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Repo     string `json:"repo,omitempty"`
	dir      string
	fresh    bool // Whether the agent has no session yet. Only the turn's own process knows.
}

// The files of a turn: the brief; the log, in ACP; the agent's own output; its
// standard error; which processes run it; and how it ended.
type turnFiles struct{ brief, log, raw, errors, run, agent, family, result string }

func (w *worker) files(turn int) turnFiles {
	file := func(format string) string { return filepath.Join(w.dir, fmt.Sprintf(format, turn)) }
	return turnFiles{
		file("brief-%d.md"), file("log-%d.jsonl"), file("raw-%d.jsonl"), file("errors-%d.txt"),
		file("run-%d"), file("agent-%d"), file("family-%d"), file("result-%d.json"),
	}
}

// result is how a turn ended, or that it hasn't.
type result struct {
	OK         bool            `json:"ok"`
	State      string          `json:"state"` // running, finished, asking, failed, stopped or lost
	Reason     string          `json:"reason"`
	Report     string          `json:"report"`
	Question   string          `json:"question,omitempty"` // What it needs to know to go on.
	Data       json.RawMessage `json:"data,omitempty"`
	Denied     []string        `json:"denied"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	Usage      *usage          `json:"usage,omitempty"`
}

func stateRoot() string {
	return filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "hench")
}

func xdg(variable, fallback string) string {
	if dir := os.Getenv(variable); filepath.IsAbs(dir) {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func workerDir(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", usageError("NAME must be letters, digits, - or _")
	}
	return filepath.Join(stateRoot(), name), nil
}

func loadWorker(name string) (*worker, error) {
	dir, err := workerDir(name)
	if err != nil {
		return nil, err
	}
	w, err := readWorker(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no worker named %s", name)
	}
	return w, err
}

func readWorker(dir string) (*worker, error) {
	w := &worker{}
	if err := readJSON(filepath.Join(dir, "worker.json"), w); err != nil {
		return nil, err
	}
	w.dir = dir
	return w, nil
}

func (w *worker) save() error { return writeJSON(filepath.Join(w.dir, "worker.json"), w) }

// allWorkers lists the workers by name.
func allWorkers() ([]*worker, error) { return workersIn(stateRoot()) }

func workersIn(dir string) ([]*worker, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var all []*worker
	for _, entry := range entries {
		if !entry.IsDir() {
			continue // Finder leaves files of its own.
		}
		w, err := readWorker(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		all = append(all, w)
	}
	return all, nil
}

func readJSON(file string, value any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

func writeJSON(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(file, append(data, '\n'))
}

// replaceFile renames the new file into place, since others read these as they change.
func replaceFile(file string, data []byte) error {
	temp := fmt.Sprintf("%s.%d", file, os.Getpid())
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, file)
}

// recordProcess notes which process does a job. A pid and a start time are never
// reused together.
func recordProcess(file string, pid int) error {
	return replaceFile(file, fmt.Appendf(nil, "%d %d\n", pid, startTime(pid)))
}

// recordedProcess is the pid in a file written by recordProcess, or 0 when that
// process is gone.
func recordedProcess(file string) int {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0
	}
	first, second, _ := strings.Cut(strings.TrimSpace(string(data)), " ")
	pid, _ := strconv.Atoi(first)
	started, _ := strconv.ParseInt(second, 10, 64)
	if pid <= 0 || started == 0 || startTime(pid) != started {
		return 0
	}
	return pid
}

// status says how a turn ended, or that it's running. It only reads files and asks
// the kernel about two processes, so it can be called often.
func (w *worker) status(turn int) (result, error) {
	files := w.files(turn)
	read := func() (result, bool, error) {
		var r result
		err := readJSON(files.result, &r)
		if errors.Is(err, fs.ErrNotExist) {
			return r, false, nil
		}
		return r, true, err
	}
	if r, ended, err := read(); ended || err != nil {
		return r, err
	}
	running := result{State: "running", Reason: "still running", Denied: []string{}}
	// Asked first: a process that's recorded during what follows isn't lost.
	_, unrecorded := os.Stat(files.run)
	if recordedProcess(files.run) != 0 {
		return running, nil
	}
	// It may have ended just now, or be starting.
	if r, ended, err := read(); ended || err != nil {
		return r, err
	}
	if errors.Is(unrecorded, fs.ErrNotExist) {
		if brief, err := os.Stat(files.brief); err == nil && time.Since(brief.ModTime()) < 5*time.Second {
			return running, nil
		}
	}
	if recordedProcess(files.agent) != 0 {
		return result{State: "lost", Reason: "hench's own process was killed, but the agent still runs; end it with: hench stop " + w.Name, Denied: []string{}}, nil
	}
	r := result{State: "lost", Reason: "ended without a result", Denied: []string{}}
	if left := loadFamily(files.family); left.alive() {
		r.Reason += ", but a command it started still runs; end it with: hench stop " + w.Name
	}
	return r, nil
}

func (r result) ended() bool { return r.State != "running" }

// settle waits for the current turn to end, up to limit unless that's negative.
func (w *worker) settle(limit time.Duration) (result, error) {
	results, err := settle([]*worker{w}, limit, false)
	if err != nil {
		return result{}, err
	}
	return results[0], nil
}

// settle waits until all the workers' turns have ended, or any of them, up to limit
// unless that's negative.
func settle(all []*worker, limit time.Duration, anyWillDo bool) ([]result, error) {
	deadline := time.Now().Add(limit)
	results := make([]result, len(all))
	for {
		ended := 0
		for i, w := range all {
			if !results[i].ended() || results[i].State == "" {
				var err error
				if results[i], err = w.status(w.Turn); err != nil {
					return nil, err
				}
			}
			if results[i].ended() {
				ended++
			}
		}
		if ended == len(all) || anyWillDo && ended > 0 {
			return results, nil
		}
		pause := pollEvery
		if limit >= 0 {
			if pause = min(pause, time.Until(deadline)); pause <= 0 {
				return results, nil
			}
		}
		time.Sleep(pause)
	}
}

// alive says whether the current turn or its agent still runs.
func (w *worker) alive() (bool, error) {
	r, err := w.status(w.Turn)
	return r.State == "running" || recordedProcess(w.files(w.Turn).agent) != 0, err
}

// busy says whether anything of the current turn still runs. What an agent left on
// purpose when its turn ended doesn't count.
func (w *worker) busy() (bool, error) {
	if alive, err := w.alive(); alive || err != nil {
		return alive, err
	}
	r, err := w.status(w.Turn)
	left := loadFamily(w.files(w.Turn).family)
	return r.State == "lost" && left.alive(), err
}

// interrupt asks the process that runs the turn to stop, which lets the agent end
// its own commands. When that process is gone, it asks the agent itself.
func (w *worker) interrupt() (result, error) {
	files := w.files(w.Turn)
	left := loadFamily(files.family)
	if alive, err := w.alive(); err != nil {
		return result{}, err
	} else if !alive {
		left.kill()
		return w.status(w.Turn)
	}
	for _, try := range []struct {
		signal   syscall.Signal
		patience time.Duration
	}{
		// The first try is longer than the time the agent is given in stream and acpAgent.
		{syscall.SIGTERM, agentPatience + 5*time.Second},
		{syscall.SIGKILL, 5 * time.Second},
	} {
		run, agent := recordedProcess(files.run), recordedProcess(files.agent)
		if agent != 0 {
			left.look(agent)
		}
		if run != 0 {
			_ = syscall.Kill(run, try.signal)
		}
		if agent != 0 && (run == 0 || try.signal == syscall.SIGKILL) {
			_ = syscall.Kill(-agent, try.signal)
		}
		for deadline := time.Now().Add(try.patience); ; time.Sleep(pollEvery) {
			alive, err := w.alive()
			if err != nil {
				return result{}, err
			}
			if !alive {
				left.kill()
				return w.status(w.Turn)
			}
			if time.Now().After(deadline) {
				break
			}
		}
	}
	return result{}, fmt.Errorf("%s didn't stop", w.Name)
}
