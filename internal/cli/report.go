package cli

import (
	"fmt"
	"os"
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
	Agent string `json:"agent"`
	Model string `json:"model"`
	Cwd   string `json:"cwd"`
	Log   string `json:"log"`
}

func describe(w *worker.Worker, r worker.Result) description {
	return description{Name: w.Name, Turn: w.Turn, Result: r, Agent: w.Agent, Model: w.Model, Cwd: w.Cwd, Log: w.Files(w.Turn).Log}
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

func (c waitCmd) Run() error {
	limit := time.Duration(-1)
	if c.For != "" {
		var err error
		if limit, err = config.ParseDuration(c.For); err != nil {
			return usageError("--for: " + err.Error())
		}
	}
	var all []*worker.Worker
	for _, name := range c.Names {
		w, err := worker.Load(name)
		if err != nil {
			return err
		}
		all = append(all, w)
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
		err = printJSON(list[0])
	case c.JSON:
		err = printJSON(list)
	default:
		for _, d := range list {
			fmt.Printf("%s: %s\n", d.Name, d.Reason)
			if d.Question != "" {
				fmt.Println(d.Question)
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

func (c statusCmd) Run() error {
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
			fmt.Fprintln(os.Stderr, "hench: no worker is running")
		}
	}
	for _, w := range chosen {
		p, err := tui.ProgressOf(w)
		if err != nil {
			return err
		}
		if !c.JSON {
			fmt.Println(p)
		} else if err := printJSON(p); err != nil {
			return err
		}
	}
	return nil
}

type reportCmd struct {
	Name string `arg:""`
	JSON bool   `help:"Print the result as JSON."`
}

func (c reportCmd) Run() error {
	w, err := worker.Load(c.Name)
	if err != nil {
		return err
	}
	r, err := w.Status(w.Turn)
	if err != nil {
		return err
	}
	say := func(format string, args ...any) { fmt.Fprintf(os.Stderr, "hench: "+format+"\n", args...) }
	if c.JSON {
		if err := printJSON(describe(w, r)); err != nil {
			return err
		}
		return status(r)
	}
	log := w.Files(w.Turn).Log
	if r.State == worker.Running {
		say("%s is still running; log: %s", w.Name, log)
		return status(r)
	}
	if text := r.Text(); text != "" {
		fmt.Println(text)
	}
	if len(r.Denied) > 0 {
		say("denied tool calls: %s", strings.Join(r.Denied, ", "))
	}
	if r.State == worker.Asking {
		say("%s needs an answer; give it with: hench resume %[1]s", w.Name)
	} else if !r.OK {
		say("%s failed (%s); log: %s", w.Name, r.Reason, log)
	}
	return status(r)
}

type listCmd struct {
	JSON bool `help:"Print them as JSON."`
}

func (l listCmd) Run() error {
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
		return printJSON(list)
	}
	for _, d := range list {
		fmt.Printf("%-24s  %-9s  turn %d  %s  %s  %s\n", d.Name, d.State, d.Turn, d.Agent, d.Model, d.Cwd)
	}
	return nil
}
