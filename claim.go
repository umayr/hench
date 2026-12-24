package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/umayr/hench/internal/disk"
)

// idle fails when something of the worker still runs. Two processes on one session would
// both write to it.
func (w *worker) idle() error {
	busy, err := w.busy()
	if err == nil && busy {
		err = fmt.Errorf("%s is still running", w.Name)
	}
	return err
}

// claim makes the worker's next turn, which starts with message.
func (w *worker) claim(message []byte) error {
	w.Turn++
	// Creating the brief claims the turn: of two resumes at once, one gets it.
	name := w.files(w.Turn).brief
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is being resumed by someone else (if not, delete %s)", w.Name, name)
	} else if err != nil {
		return err
	}
	_, err = file.Write(message)
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(name)) // Or it would count as claimed.
	}
	return nil
}

// reply sends the worker a message after a turn, and returns it as it is from then on.
func (w *worker) reply(turn int, message string) (*worker, error) {
	next, err := Read(w.dir) // It may have changed since the view opened.
	if err != nil {
		return nil, err
	}
	if next.Turn != turn {
		return nil, fmt.Errorf("%s was sent a message since", w.Name)
	}
	if err := next.idle(); err != nil {
		return nil, err
	}
	if err := next.claim([]byte(message + "\n")); err != nil {
		return nil, err
	}
	return next, next.launch()
}

// answered says whether the worker was sent a message after this turn.
func (w *worker) answered(turn int) bool { return disk.IsFile(w.files(turn + 1).brief) }
