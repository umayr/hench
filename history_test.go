package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/worker"
)

func TestDeletedWorkersGoToTheHistoryWhenItIsOn(t *testing.T) {
	r := rig.New(t)
	for range 2 {
		r.OK("one", "start", "parser")
		r.OK("", "wait", "parser")
		r.OK("", "rm", "parser")
	}
	rig.Equal(t, len(r.History()), 0)

	r.Config("history = '30d'\n")
	for range 2 { // The second doesn't replace the first.
		r.OK("one", "start", "parser")
		r.OK("", "wait", "parser")
		r.OK("", "rm", "parser")
	}
	kept := r.History()
	rig.Equal(t, len(kept), 2)
	files, _ := os.ReadDir(kept[0])
	var names []string
	for _, file := range files {
		names = append(names, file.Name())
	}
	rig.Same(t, names, "brief-1.md", "log-1.jsonl", "result-1.json", "worker.json")
	rig.Equal(t, r.OK("", "list"), "") // It's no worker any more.
	rig.Matches(t, r.Run("", "report", "parser").Err, "no worker")

	// What's too old goes with the next start or rm.
	old := filepath.Join(filepath.Dir(kept[0]), fmt.Sprintf("parser.%d", time.Now().Add(-31*24*time.Hour).UnixMilli()))
	if err := os.Rename(kept[0], old); err != nil {
		t.Fatal(err)
	}
	r.OK("one", "start", "parser")
	rig.Same(t, r.History(), kept[1])
	r.OK("", "wait", "parser")

	// Settings that are wrong lose nothing.
	r.Config("history = 'x'\n")
	got := r.Run("", "rm", "parser")
	rig.Equal(t, got.Code, cli.ExitFailed)
	rig.Matches(t, got.Err, "not a duration")
	rig.Matches(t, r.OK("", "list"), "^parser")
}

func TestOldWorkersGoToTheHistoryToo(t *testing.T) {
	r := rig.New(t)
	r.Config("history = '30d'\nkeep_logs = '0s'\n")
	r.OK("one", "start", "old")
	r.OK("", "wait", "old")
	r.OK("one", "start", "parser")
	rig.Equal(t, len(r.History()), 1)
}

func TestKeepLogsDeletesOldWorkersOnly(t *testing.T) {
	r := rig.New(t)
	for _, name := range []string{"old", "recent"} {
		r.OK("one", "start", name)
		r.OK("", "wait", name)
	}
	r.Write("state/hench/.DS_Store", "Finder's")
	r.OK("hold", "start", "lost")
	files := (&worker.Worker{Dir: filepath.Join(r.Root, "state/hench/lost")}).Files(1)
	rig.Until(t, "the agent", func() bool { return proc.Recorded(files.Agent) != 0 })
	rig.End(t, proc.Recorded(files.Run), proc.Recorded(files.Agent))
	past := time.Now().Add(-48 * time.Hour)
	rig.Until(t, "the end", func() bool { return strings.Contains(r.Run("", "wait", "lost", "--for", "0s").Out, "ended") })
	if err := os.Chtimes(filepath.Join(r.Root, "state/hench/lost/log-1.jsonl"), past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(r.Root, "state/hench/old/result-1.json"), past, past); err != nil {
		t.Fatal(err)
	}
	r.OK("one", "start", "parser")
	rig.Matches(t, r.OK("", "list"), `(?s)old.*parser.*recent`)
	r.Config("keep_logs = '1d'\n")
	r.OK("one", "start", "another")
	rig.Matches(t, r.OK("", "list"), `^another.*\nparser.*\nrecent.*\n$`)
}
