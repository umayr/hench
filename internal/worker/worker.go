// Package worker keeps the workers: what each was told to do, how its turns stand and the
// git worktree it has. Everything is in files, which any hench process may read.
package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
)

// AgentPatience is how long an agent gets to stop on its own before it's killed.
const AgentPatience = 10 * time.Second

// Worker is one agent session and the folder that holds everything about it. Each
// start or resume is a turn, with its own numbered files.
type Worker struct {
	Name    string          `json:"name"`
	Agent   string          `json:"agent"`
	Model   string          `json:"model,omitempty"`
	Effort  string          `json:"effort,omitempty"`
	Cwd     string          `json:"cwd"`
	Light   bool            `json:"light,omitempty"`
	Schema  json.RawMessage `json:"schema,omitempty"`
	Session string          `json:"session"`
	Turn    int             `json:"turn"`
	Limit   string          `json:"limit,omitempty"`  // How long a turn may take.
	Budget  string          `json:"budget,omitempty"` // What a turn may spend, in US dollars.
	// The folder and branch hench made for it, with --worktree.
	Worktree string `json:"worktree,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Dir      string `json:"-"` // Where its files are.
}

// TurnFiles are the files of a turn: the brief; the log, in ACP; the agent's own output; its
// standard error; which processes run it; and how it ended.
type TurnFiles struct{ Brief, Log, Raw, Errors, Run, Agent, Family, Result string }

// Files names a turn's files, whether they exist or not.
func (w *Worker) Files(turn int) TurnFiles {
	file := func(format string) string { return filepath.Join(w.Dir, fmt.Sprintf(format, turn)) }
	return TurnFiles{
		Brief: file("brief-%d.md"), Log: file("log-%d.jsonl"), Raw: file("raw-%d.jsonl"), Errors: file("errors-%d.txt"),
		Run: file("run-%d"), Agent: file("agent-%d"), Family: file("family-%d"), Result: file("result-%d.json"),
	}
}

// Status says how a turn ended, or that it's running. It only reads files and asks
// the kernel about two processes, so it can be called often.
func (w *Worker) Status(turn int) (Result, error) {
	files := w.Files(turn)
	read := func() (Result, bool, error) {
		var r Result
		err := disk.ReadJSON(files.Result, &r)
		if errors.Is(err, fs.ErrNotExist) {
			return r, false, nil
		}
		return r, true, err
	}
	if r, ended, err := read(); ended || err != nil {
		return r, err
	}
	running := Result{State: Running, Reason: "still running", Denied: []string{}}
	// Asked first: a process that's recorded during what follows isn't lost.
	_, unrecorded := os.Stat(files.Run)
	if proc.Recorded(files.Run) != 0 {
		return running, nil
	}
	// It may have ended just now, or be starting.
	if r, ended, err := read(); ended || err != nil {
		return r, err
	}
	if errors.Is(unrecorded, fs.ErrNotExist) {
		if brief, err := os.Stat(files.Brief); err == nil && time.Since(brief.ModTime()) < 5*time.Second {
			return running, nil
		}
	}
	if proc.Recorded(files.Agent) != 0 {
		return Result{State: Lost, Reason: "hench's own process was killed, but the agent still runs; end it with: hench stop " + w.Name, Denied: []string{}}, nil
	}
	r := Result{State: Lost, Reason: "ended without a result", Denied: []string{}}
	if left := proc.LoadFamily(files.Family); left.Alive() {
		r.Reason += ", but a command it started still runs; end it with: hench stop " + w.Name
	}
	return r, nil
}

// alive says whether the current turn or its agent still runs.
func (w *Worker) alive() (bool, error) {
	r, err := w.Status(w.Turn)
	return r.State == Running || proc.Recorded(w.Files(w.Turn).Agent) != 0, err
}

// Busy says whether anything of the current turn still runs. What an agent left on
// purpose when its turn ended doesn't count.
func (w *Worker) Busy() (bool, error) {
	if alive, err := w.alive(); alive || err != nil {
		return alive, err
	}
	r, err := w.Status(w.Turn)
	left := proc.LoadFamily(w.Files(w.Turn).Family)
	return r.State == Lost && left.Alive(), err
}

// Interrupt asks the process that runs the turn to stop, which lets the agent end
// its own commands. When that process is gone, it asks the agent itself.
func (w *Worker) Interrupt() (Result, error) {
	files := w.Files(w.Turn)
	left := proc.LoadFamily(files.Family)
	if alive, err := w.alive(); err != nil {
		return Result{}, err
	} else if !alive {
		left.Kill()
		return w.Status(w.Turn)
	}
	for _, try := range []struct {
		signal   syscall.Signal
		patience time.Duration
	}{
		// The first try is longer than the time the agent is given in stream and acpAgent.
		{syscall.SIGTERM, AgentPatience + 5*time.Second},
		{syscall.SIGKILL, 5 * time.Second},
	} {
		run, agent := proc.Recorded(files.Run), proc.Recorded(files.Agent)
		if agent != 0 {
			left.Look(agent)
		}
		if run != 0 {
			_ = syscall.Kill(run, try.signal)
		}
		if agent != 0 && (run == 0 || try.signal == syscall.SIGKILL) {
			_ = syscall.Kill(-agent, try.signal)
		}
		for deadline := time.Now().Add(try.patience); ; time.Sleep(PollEvery) {
			alive, err := w.alive()
			if err != nil {
				return Result{}, err
			}
			if !alive {
				left.Kill()
				return w.Status(w.Turn)
			}
			if time.Now().After(deadline) {
				break
			}
		}
	}
	return Result{}, fmt.Errorf("%s didn't stop", w.Name)
}

// SetBudget is what each turn from now on may spend, in US dollars. 0 is no limit.
func (w *Worker) SetBudget(budget string) error {
	allowed, err := strconv.ParseFloat(budget, 64)
	if err != nil || !(allowed >= 0) || math.IsInf(allowed, 1) {
		return fmt.Errorf("%q is not an amount in US dollars, such as 5 or 0.5", budget)
	}
	w.Budget = strconv.FormatFloat(allowed, 'f', -1, 64)
	if allowed == 0 {
		w.Budget = ""
	}
	return nil
}

// SetLimit is how long each turn from now on may take. 0 is no limit.
func (w *Worker) SetLimit(limit string) error {
	allowed, err := config.ParseDuration(limit)
	if err != nil {
		return err
	}
	w.Limit = limit
	if allowed == 0 {
		w.Limit = ""
	}
	return nil
}
