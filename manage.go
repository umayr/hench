package main

import (
	"fmt"

	"github.com/umayr/hench/internal/config"
)

type attachCmd struct {
	Name string `arg:""`
}

func (a attachCmd) Run(c *config.Config) error {
	w, err := Load(a.Name)
	if err != nil {
		return err
	}
	return Show(w, 1, w.Turn, c)
}

type stopCmd struct {
	Name string `arg:""`
}

func (s stopCmd) Run() error {
	w, err := Load(s.Name)
	if err != nil {
		return err
	}
	r, err := w.status(w.Turn)
	if busy, failed := w.busy(); err == nil && failed == nil && busy {
		r, err = w.interrupt()
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", w.Name, r.Reason)
	return nil
}

type rmCmd struct {
	Names        []string `arg:"" name:"name"`
	KeepWorktree bool     `help:"Leave the folder and branch that --worktree made."`
	Ignored      bool     `help:"Delete files that git ignores in that folder too, such as installed packages."`
}

func (c rmCmd) Run(settings *config.Config) error {
	var all []*worker
	for _, name := range c.Names {
		w, err := Load(name)
		if err != nil {
			return err
		}
		if busy, err := w.busy(); err != nil {
			return err
		} else if busy {
			return fmt.Errorf("%s is still running; nothing was deleted", name)
		}
		all = append(all, w)
	}
	if !c.KeepWorktree {
		if err := checkUnsaved(all, c.Ignored); err != nil {
			return err
		}
	}
	for _, w := range all {
		if err := w.delete(settings, c.KeepWorktree); err != nil {
			return err
		}
		fmt.Printf("%s: deleted\n", w.Name)
	}
	return nil
}

type browseCmd struct{}

func (browseCmd) Run(c *config.Config) error { return browse(c) }
