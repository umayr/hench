package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
)

func Root() string {
	return filepath.Join(disk.XDG("XDG_STATE_HOME", ".local/state"), "hench")
}

// ErrInvalidName says what a name may be.
var ErrInvalidName = errors.New("NAME must be letters, digits, - or _")

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func workerDir(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", ErrInvalidName
	}
	return filepath.Join(Root(), name), nil
}

func Load(name string) (*worker, error) {
	dir, err := workerDir(name)
	if err != nil {
		return nil, err
	}
	w, err := Read(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no worker named %s", name)
	}
	return w, err
}

func Read(dir string) (*worker, error) {
	w := &worker{}
	if err := disk.ReadJSON(filepath.Join(dir, "worker.json"), w); err != nil {
		return nil, err
	}
	w.dir = dir
	return w, nil
}

func (w *worker) save() error { return disk.WriteJSON(filepath.Join(w.dir, "worker.json"), w) }

// All lists the workers by name.
func All() ([]*worker, error) { return In(Root()) }

func In(dir string) ([]*worker, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var all []*worker
	for _, entry := range entries {
		if !entry.IsDir() {
			continue // Finder leaves files of its own.
		}
		w, err := Read(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		all = append(all, w)
	}
	return all, nil
}

// New is a worker before its first turn. create writes it down.
func New(name string) (*worker, error) {
	dir, err := workerDir(name)
	if err != nil {
		return nil, err
	}
	return &worker{Name: name, Session: uuid(), Turn: 1, dir: dir}, nil
}

// create makes the worker's folder with its first brief and, when it's to have one, its
// worktree. Nothing is left of it when that fails.
func (w *worker) create(c *config.Config, brief []byte, worktree bool) error {
	if err := os.MkdirAll(Root(), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(w.dir, 0o700); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists: resume it, remove it, or pick another name", w.Name)
	} else if err != nil {
		return err
	}
	err := os.WriteFile(w.files(1).brief, brief, 0o600)
	if err == nil && worktree {
		err = w.addWorktree(c.Worktrees)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(w.dir))
	}
	return nil
}
