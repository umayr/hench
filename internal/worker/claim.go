package worker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/umayr/hench/internal/disk"
)

// Idle fails when something of the worker still runs. Two processes on one session would
// both write to it.
func (w *Worker) Idle() error {
	busy, err := w.Busy()
	if err == nil && busy {
		err = fmt.Errorf("%s is still running", w.Name)
	}
	return err
}

// Claim makes the worker's next turn, which starts with message.
func (w *Worker) Claim(message []byte) error {
	w.Turn++
	// Creating the brief claims the turn: of two resumes at once, one gets it.
	name := w.Files(w.Turn).Brief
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

// Reply sends the worker a message after a turn, and returns it as it is from then on.
func (w *Worker) Reply(turn int, message string) (*Worker, error) {
	next, err := Read(w.Dir) // It may have changed since the view opened.
	if err != nil {
		return nil, err
	}
	if next.Turn != turn {
		return nil, fmt.Errorf("%s was sent a message since", w.Name)
	}
	if err := next.Idle(); err != nil {
		return nil, err
	}
	if err := next.Claim([]byte(message + "\n")); err != nil {
		return nil, err
	}
	return next, next.Launch()
}

// Answered says whether the worker was sent a message after this turn.
func (w *Worker) Answered(turn int) bool { return disk.IsFile(w.Files(turn + 1).Brief) }
