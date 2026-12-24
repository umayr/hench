package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

func stateRoot() string {
	return filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "hench")
}

// errInvalidName says what a name may be.
var errInvalidName = errors.New("NAME must be letters, digits, - or _")

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func workerDir(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", errInvalidName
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

// newWorker is a worker before its first turn. create writes it down.
func newWorker(name string) (*worker, error) {
	dir, err := workerDir(name)
	if err != nil {
		return nil, err
	}
	return &worker{Name: name, Session: uuid(), Turn: 1, dir: dir}, nil
}

// create makes the worker's folder with its first brief and, when it's to have one, its
// worktree. Nothing is left of it when that fails.
func (w *worker) create(c *config, brief []byte, worktree bool) error {
	if err := os.MkdirAll(stateRoot(), 0o700); err != nil {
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
