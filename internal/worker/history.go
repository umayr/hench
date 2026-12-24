package worker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/hench/internal/config"
)

// HistoryRoot is where deleted workers' transcripts are kept. No worker's name starts
// with a dot.
func HistoryRoot() string { return filepath.Join(Root(), ".history") }

// What's worth reading later. The agent's own output has nearly the same as the log, at
// several times the size.
var kept = regexp.MustCompile(`^(worker\.json|brief-\d+\.md|log-\d+\.jsonl|result-\d+\.json)$`)

// Remove deletes a worker's files, or moves them to the history when that's on.
func (w *Worker) Remove(c *config.Config) error {
	if c.History == "" {
		return os.RemoveAll(w.Dir)
	}
	if err := os.MkdirAll(HistoryRoot(), 0o700); err != nil {
		return err
	}
	// The time keeps workers of one name apart, and says when each is to go.
	dir := filepath.Join(HistoryRoot(), fmt.Sprintf("%s.%d", w.Name, time.Now().UnixMilli()))
	if err := os.Rename(w.Dir, dir); err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	for _, file := range files {
		if !kept.MatchString(file.Name()) {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dir, file.Name())))
		}
	}
	return err
}

// PruneHistory deletes what has been in the history for longer than it's kept.
func PruneHistory(c *config.Config) error {
	if c.History == "" {
		return nil
	}
	keep, err := config.ParseDuration(c.History)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(HistoryRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		_, stamp, _ := strings.Cut(entry.Name(), ".")
		deleted, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || time.Since(time.UnixMilli(deleted)) <= keep {
			continue
		}
		if err := os.RemoveAll(filepath.Join(HistoryRoot(), entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Prune deletes workers that ended longer ago than keep_logs, and what's too old for the
// history.
func Prune(c *config.Config) error {
	if err := PruneHistory(c); err != nil {
		return err
	}
	if c.KeepLogs == "" {
		return nil
	}
	keep, err := config.ParseDuration(c.KeepLogs)
	if err != nil {
		return err
	}
	all, err := All()
	if err != nil {
		return err
	}
	for _, w := range all {
		ended, err := os.Stat(w.Files(w.Turn).Result)
		if errors.Is(err, fs.ErrNotExist) {
			// It was lost, unless it's still running.
			if busy, failed := w.Busy(); failed == nil && !busy {
				ended, err = os.Stat(w.Files(w.Turn).Log)
			}
		}
		// One with a worktree of its own goes only when asked: there may be work in it.
		if err == nil && w.Worktree == "" && time.Since(ended.ModTime()) > keep {
			if err := w.Remove(c); err != nil {
				return err
			}
		}
	}
	return nil
}
