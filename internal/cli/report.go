package cli

import (
	"slices"
	"strings"
	"time"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/tui"
	"github.com/umayr/hench/internal/worker"
)

// description is a worker's turn as --json prints it.
type description struct {
	Name string `json:"name"`
	Turn int    `json:"turn"`
	worker.Result
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Cwd    string `json:"cwd"`
	Log    string `json:"log"`
	of     *worker.Worker
}

func describe(w *worker.Worker, r worker.Result) description {
	return description{Name: w.Name, Turn: w.Turn, Result: r, Agent: w.Agent, Model: w.Model, Effort: w.Effort, Cwd: w.Cwd, Log: w.Files(w.Turn).Log, of: w}
}

func status(r worker.Result) error {
	switch {
	case r.State == worker.Running:
		return exitError(ExitRunning)
	case r.State == worker.Asking:
		return exitError(ExitAsking)
	case !r.OK:
		return exitError(ExitFailed)
	}
	return nil
}

type waitCmd struct {
	Names []string `arg:"" name:"name"`
	Any   bool     `help:"Return as soon as one of them has ended."`
	For   string   `placeholder:"DURATION" help:"Give up after this long, such as 30s, 10m or 1h30m."`
	JSON  bool     `help:"Print the result as JSON: a list when there are several workers."`
}

func (c waitCmd) Run(p printer) error {
	limit := time.Duration(-1)
	if c.For != "" {
		var err error
		if limit, err = config.ParseDuration(c.For); err != nil {
			return usageError("--for: " + err.Error())
		}
	}
	all, err := loadEach(c.Names)
	if err != nil {
		return err
	}
	results, err := worker.Settle(all, limit, c.Any)
	if err != nil {
		return err
	}
	var list []description
	var worst error
	for i, r := range results {
		// Those still running aren't news when any will do.
		if r.State == worker.Running && c.Any && slices.ContainsFunc(results, worker.Result.Ended) {
			continue
		}
		list = append(list, describe(all[i], r))
		// Still running outweighs failed, which outweighs a question.
		if err := status(r); err != nil && worst != exitError(ExitRunning) && (worst == nil || err != exitError(ExitAsking)) {
			worst = err
		}
	}
	switch {
	case c.JSON && len(all) == 1:
		err = p.json(list[0])
	case c.JSON:
		err = p.json(list)
	default:
		for _, d := range list {
			said := d.Reason
			if d.State == worker.Running {
				progress, err := tui.ProgressOf(d.of)
				if err != nil {
					return err
				}
				said += progress.Silence()
			}
			p.printf("%s: %s\n", d.Name, said)
			if d.Question != "" {
				p.printf("%s\n", d.Question)
			}
		}
	}
	if err != nil {
		return err
	}
	return worst
}

type statusCmd struct {
	Names []string `arg:"" optional:"" name:"name" help:"The workers. All that are running, unless given."`
	JSON  bool     `help:"Print it as JSON, one line per worker."`
}

func (c statusCmd) Run(p printer) error {
	var chosen []*worker.Worker
	for _, name := range c.Names {
		w, err := worker.Load(name)
		if err != nil {
			return err
		}
		chosen = append(chosen, w)
	}
	if len(c.Names) == 0 {
		all, err := worker.All()
		if err != nil {
			return err
		}
		for _, w := range all {
			if r, err := w.Status(w.Turn); err != nil {
				return err
			} else if r.State == worker.Running {
				chosen = append(chosen, w)
			}
		}
		if len(chosen) == 0 {
			p.complain("no worker is running")
		}
	}
	for _, w := range chosen {
		progress, err := tui.ProgressOf(w)
		if err != nil {
			return err
		}
		if !c.JSON {
			p.printf("%s\n", progress)
		} else if err := p.json(progress); err != nil {
			return err
		}
	}
	return nil
}

type reportCmd struct {
	Name string `arg:""`
	JSON bool   `help:"Print the result as JSON."`
}

func (c reportCmd) Run(p printer) error {
	w, err := worker.Load(c.Name)
	if err != nil {
		return err
	}
	r, err := w.Status(w.Turn)
	if err != nil {
		return err
	}
	if c.JSON {
		if err := p.json(describe(w, r)); err != nil {
			return err
		}
		return status(r)
	}
	log := w.Files(w.Turn).Log
	if r.State == worker.Running {
		p.complain("%s is still running; log: %s", w.Name, log)
		return status(r)
	}
	if text := r.Text(); text != "" {
		p.printf("%s\n", text)
	}
	if len(r.Denied) > 0 {
		p.complain("denied tool calls: %s", strings.Join(r.Denied, ", "))
	}
	if r.State == worker.Asking {
		p.complain("%s needs an answer; give it with: hench resume %[1]s", w.Name)
	} else if !r.OK {
		p.complain("%s failed (%s); log: %s", w.Name, r.Reason, log)
	}
	return status(r)
}

type listCmd struct {
	JSON bool `help:"Print them as JSON."`
}

func (l listCmd) Run(p printer) error {
	all, err := worker.All()
	if err != nil {
		return err
	}
	list := []description{}
	for _, w := range all {
		r, err := w.Status(w.Turn)
		if err != nil {
			return err
		}
		list = append(list, describe(w, r))
	}
	if l.JSON {
		return p.json(list)
	}
	for _, d := range list {
		p.printf("%-24s  %-9s  turn %d  %s  %s  %s\n", d.Name, d.State, d.Turn, d.Agent, tui.WithEffort(d.Model, d.Effort), d.Cwd)
	}
	return nil
}
