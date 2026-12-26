package cli

import (
	"fmt"
	"sync"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/tui"
	"github.com/umayr/hench/internal/worker"
)

type attachCmd struct {
	Name string `arg:""`
}

func (a attachCmd) Run(c *config.Config, p printer) error {
	w, err := worker.Load(a.Name)
	if err != nil {
		return err
	}
	return tui.Show(p.out, w, 1, w.Turn, c)
}

// loadEach reads the workers of those names, each once, however often it's named. A disk
// that ignores case loads "A" as "a" too, so it's their own names that are compared.
func loadEach(names []string) ([]*worker.Worker, error) {
	var all []*worker.Worker
	seen := map[string]bool{}
	for _, name := range names {
		w, err := worker.Load(name)
		if err != nil {
			return nil, err
		}
		if !seen[w.Name] {
			seen[w.Name] = true
			all = append(all, w)
		}
	}
	return all, nil
}

type stopCmd struct {
	Names []string `arg:"" name:"name"`
}

func (s stopCmd) Run(p printer) error {
	// All are read first: nothing is stopped when a name is unknown.
	all, err := loadEach(s.Names)
	if err != nil {
		return err
	}
	// At once, since each may take a while to end.
	results := make([]worker.Result, len(all))
	errs := make([]error, len(all))
	var done sync.WaitGroup
	for i, w := range all {
		done.Go(func() { results[i], errs[i] = stop(w) })
	}
	done.Wait()
	var failed error
	for i, w := range all {
		if errs[i] != nil {
			p.complain("%v", errs[i])
			failed = exitError(ExitFailed)
			continue
		}
		p.printf("%s: %s\n", w.Name, results[i].Reason)
	}
	return failed
}

// stop ends what still runs of a worker's turn and says how the turn ended.
func stop(w *worker.Worker) (worker.Result, error) {
	r, err := w.Status(w.Turn)
	if busy, failed := w.Busy(); err == nil && failed == nil && busy {
		r, err = w.Interrupt()
	}
	return r, err
}

type rmCmd struct {
	Names        []string `arg:"" name:"name"`
	KeepWorktree bool     `help:"Leave the folder and branch that --worktree made."`
	Ignored      bool     `help:"Delete files that git ignores in that folder too, such as installed packages."`
}

func (c rmCmd) Run(settings *config.Config, p printer) error {
	all, err := loadEach(c.Names)
	if err != nil {
		return err
	}
	for _, w := range all {
		if busy, err := w.Busy(); err != nil {
			return err
		} else if busy {
			return fmt.Errorf("%s is still running; nothing was deleted", w.Name)
		}
	}
	if !c.KeepWorktree {
		if err := worker.CheckUnsaved(all, c.Ignored); err != nil {
			return err
		}
	}
	for _, w := range all {
		if err := w.Delete(settings, c.KeepWorktree); err != nil {
			return err
		}
		p.printf("%s: deleted\n", w.Name)
	}
	return nil
}

type browseCmd struct{}

func (browseCmd) Run(c *config.Config) error { return tui.Browse(c) }
