package cli

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"

	"github.com/umayr/hench/internal/agent"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/worker"
)

type startCmd struct {
	Name     string `arg:"" help:"A name for the worker: letters, digits, - or _."`
	Agent    string `help:"claude, pi, or one from the settings."`
	Model    string `help:"The agent's model. Claude's is sonnet unless given."`
	Effort   string `help:"How hard the model thinks, where the agent has a setting for it."`
	Cwd      string `default:"." help:"The folder to work in."`
	Light    *bool  `negatable:"" help:"Leave out your hooks, plugins, skills and MCP servers, for a much shorter prompt."`
	Schema   string `help:"A file with the JSON Schema the report must match."`
	Worktree bool   `help:"Give it a git worktree and branch of its own, by its name, from the commit --cwd is on."`
	Limit    string `placeholder:"DURATION" help:"Stop a turn that takes longer than this, such as 30m or 2h. It can still be resumed."`
	Budget   string `placeholder:"USD" help:"Stop a turn that has spent this much, at API list prices. Claude only."`
	NoPane   bool   `help:"Open no pane."`
}

func (s startCmd) Run(c *config.Config, p printer) error {
	w, err := s.worker(c)
	if err != nil {
		return err
	}
	brief, err := readInput()
	if err != nil {
		return err
	}
	if err := worker.Prune(c); err != nil {
		return err
	}
	if err := w.Create(c, brief, s.Worktree); err != nil {
		return err
	}
	return begin(w, c, s.NoPane, p)
}

// worker is the one the flags and settings describe, with nothing of it on disk yet.
func (s startCmd) worker(c *config.Config) (*worker.Worker, error) {
	w, err := worker.New(s.Name)
	if err != nil {
		return nil, err
	}
	w.Agent = cmp.Or(s.Agent, c.Agent)
	if w.Cwd, err = filepath.Abs(disk.ExpandHome(s.Cwd)); err != nil {
		return nil, err
	}
	if info, err := os.Stat(w.Cwd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", w.Cwd)
	}
	settings := c.Agents[w.Agent]
	w.Model = cmp.Or(s.Model, settings.Model)
	w.Effort = cmp.Or(s.Effort, settings.Effort)
	w.Light = settings.Light
	if s.Light != nil {
		w.Light = *s.Light
	}
	if err := agent.Prepare(c, w); err != nil {
		return nil, err
	}
	if err := setLimit(w, s.Limit); err != nil {
		return nil, err
	}
	if err := setBudget(c, w, s.Budget); err != nil {
		return nil, err
	}
	// There's nothing to remove yet, so 0 is a mistake.
	if s.Budget != "" && w.Budget == "" {
		return nil, usageError("--budget: give an amount above 0")
	}
	if s.Schema != "" {
		if err := disk.ReadJSON(s.Schema, &w.Schema); err != nil {
			return nil, err
		}
		if err := agent.CheckSchema(w.Schema); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// setLimit changes how long the worker's turns may take, if the flag was given.
func setLimit(w *worker.Worker, limit string) error {
	if limit == "" {
		return nil
	}
	if err := w.SetLimit(limit); err != nil {
		return usageError("--limit: " + err.Error())
	}
	return nil
}

// setBudget changes what the worker's turns may spend, if the flag was given.
func setBudget(c *config.Config, w *worker.Worker, budget string) error {
	if budget == "" {
		return nil
	}
	if !agent.TakesBudget(c, w.Agent) {
		return usageError(w.Agent + " has no --budget: only claude can limit what it spends")
	}
	if err := w.SetBudget(budget); err != nil {
		return usageError("--budget: " + err.Error())
	}
	return nil
}

// begin launches the worker's turn, opens its pane and says what was started.
func begin(w *worker.Worker, c *config.Config, noPane bool, p printer) error {
	if err := w.Launch(); err != nil {
		return err
	}
	pane := ""
	if !noPane {
		var err error
		if pane, err = openPane(c, w); err != nil {
			p.complain("could not open a pane, but %s is running: %v", w.Name, err)
		}
	}
	return p.json(map[string]any{"name": w.Name, "turn": w.Turn, "pane": pane, "dir": w.Dir, "cwd": w.Cwd})
}

type resumeCmd struct {
	Name   string `arg:""`
	Model  string `help:"Go on with another model. The effort is then its usual one, unless given."`
	Effort string `help:"Go on with another effort."`
	Limit  string `placeholder:"DURATION" help:"Change how long a turn may take. 0 is no limit."`
	Budget string `placeholder:"USD" help:"Change what a turn may spend. 0 is no limit."`
	NoPane bool   `help:"Open no pane."`
}

func (r resumeCmd) Run(c *config.Config, p printer) error {
	w, err := worker.Load(r.Name)
	if err != nil {
		return err
	}
	if err := w.Idle(); err != nil {
		return err
	}
	if r.Model != "" {
		w.Model, w.Effort = r.Model, c.Agents[w.Agent].Effort
	}
	if r.Effort != "" {
		w.Effort = r.Effort
	}
	if r.Model != "" || r.Effort != "" {
		if err := agent.Prepare(c, w); err != nil {
			return err
		}
	}
	if err := setLimit(w, r.Limit); err != nil {
		return err
	}
	if err := setBudget(c, w, r.Budget); err != nil {
		return err
	}
	message, err := readInput()
	if err != nil {
		return err
	}
	if err := w.Claim(message); err != nil {
		return err
	}
	return begin(w, c, r.NoPane, p)
}
