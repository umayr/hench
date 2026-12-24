package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	running := result{State: stateRunning, Reason: "still running", Denied: []string{}}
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
		return result{State: stateLost, Reason: "hench's own process was killed, but the agent still runs; end it with: hench stop " + w.Name, Denied: []string{}}, nil
	}
	r := result{State: stateLost, Reason: "ended without a result", Denied: []string{}}
	if left := loadFamily(files.family); left.alive() {
		r.Reason += ", but a command it started still runs; end it with: hench stop " + w.Name
	}
	return r, nil
}

// alive says whether the current turn or its agent still runs.
func (w *worker) alive() (bool, error) {
	r, err := w.status(w.Turn)
	return r.State == stateRunning || recordedProcess(w.files(w.Turn).agent) != 0, err
}

// busy says whether anything of the current turn still runs. What an agent left on
// purpose when its turn ended doesn't count.
func (w *worker) busy() (bool, error) {
	if alive, err := w.alive(); alive || err != nil {
		return alive, err
	}
	r, err := w.status(w.Turn)
	left := loadFamily(w.files(w.Turn).family)
	return r.State == stateLost && left.alive(), err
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

// setLimit is how long each turn from now on may take. 0 is no limit.
func (w *worker) setLimit(limit string) error {
	allowed, err := parseDuration(limit)
	if err != nil {
		return err
	}
	w.Limit = limit
	if allowed == 0 {
		w.Limit = ""
	}
	return nil
}
