package cli

import (
	"fmt"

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

type stopCmd struct {
	Name string `arg:""`
}

func (s stopCmd) Run(p printer) error {
	w, err := worker.Load(s.Name)
	if err != nil {
		return err
	}
	r, err := w.Status(w.Turn)
	if busy, failed := w.Busy(); err == nil && failed == nil && busy {
		r, err = w.Interrupt()
	}
	if err != nil {
		return err
	}
	p.printf("%s: %s\n", w.Name, r.Reason)
	return nil
}

type rmCmd struct {
	Names        []string `arg:"" name:"name"`
	KeepWorktree bool     `help:"Leave the folder and branch that --worktree made."`
	Ignored      bool     `help:"Delete files that git ignores in that folder too, such as installed packages."`
}

func (c rmCmd) Run(settings *config.Config, p printer) error {
	var all []*worker.Worker
	for _, name := range c.Names {
		w, err := worker.Load(name)
		if err != nil {
			return err
		}
		if busy, err := w.Busy(); err != nil {
			return err
		} else if busy {
			return fmt.Errorf("%s is still running; nothing was deleted", name)
		}
		all = append(all, w)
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
