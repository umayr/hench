package worker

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

// Root is the folder that has all the workers'.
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

// Load reads the worker of that name.
func Load(name string) (*Worker, error) {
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

// Read reads the worker in a folder.
func Read(dir string) (*Worker, error) {
	w := &Worker{}
	if err := disk.ReadJSON(filepath.Join(dir, "worker.json"), w); err != nil {
		return nil, err
	}
	w.Dir = dir
	return w, nil
}

// Save writes the worker down. Its turns have files of their own.
func (w *Worker) Save() error { return disk.WriteJSON(filepath.Join(w.Dir, "worker.json"), w) }

// All lists the workers by name.
func All() ([]*Worker, error) { return AllIn(Root()) }

// AllIn lists those with their folders in dir, by name. A deleted one's is in HistoryRoot.
func AllIn(dir string) ([]*Worker, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var all []*Worker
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

// New is a worker before its first turn. Create writes it down.
func New(name string) (*Worker, error) {
	dir, err := workerDir(name)
	if err != nil {
		return nil, err
	}
	return &Worker{Name: name, Session: NewSession(), Turn: 1, Dir: dir}, nil
}

// Create makes the worker's folder with its first brief and, when it's to have one, its
// worktree. Nothing is left of it when that fails.
func (w *Worker) Create(c *config.Config, brief []byte, worktree bool) error {
	if err := os.MkdirAll(Root(), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(w.Dir, 0o700); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists: resume it, remove it, or pick another name", w.Name)
	} else if err != nil {
		return err
	}
	err := os.WriteFile(w.Files(1).Brief, brief, 0o600)
	if err == nil && worktree {
		err = w.addWorktree(c.Worktrees)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(w.Dir))
	}
	return nil
}
