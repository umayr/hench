package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/rig"
)

func TestHeavyCommandsShareTheSlots(t *testing.T) {
	r := rig.New(t)
	r.Config("heavy = 1\n")
	held, free := filepath.Join(r.Root, "held"), filepath.Join(r.Root, "free")
	// It leaves something running, which must not keep the slot.
	first := make(chan rig.Ran, 1)
	go func() {
		first <- r.Run("", "heavy", "sh", "-c", `sleep 5 >/dev/null 2>&1 & touch "$0"; while [ ! -e "$1" ]; do sleep 0.05; done`, held, free)
	}()
	rig.Until(t, "the first", func() bool { return disk.IsFile(held) })
	second := make(chan rig.Ran, 1)
	go func() { second <- r.Run("", "heavy", "--", "echo", "-n", "ran") }()
	select {
	case <-second:
		t.Fatal("the second didn't wait")
	case <-time.After(500 * time.Millisecond):
	}
	if err := os.WriteFile(free, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.Equal(t, (<-first).Code, 0)
	got := <-second
	rig.Equal(t, got.Out, "ran")
	rig.Equal(t, got.Err, "hench: waiting, 1 heavy commands are running\n")
}

func TestHeavyCommandIsLikeTheCommandItself(t *testing.T) {
	r := rig.New(t)
	r.Config("heavy = 1\n")
	rig.Equal(t, r.Run("in", "heavy", "cat").Out, "in")
	rig.Equal(t, r.Run("", "heavy", "sh", "-c", "exit 7").Code, 7)
	rig.Equal(t, r.Run("", "heavy", "sh", "-c", "kill -TERM $$").Code, 143)
	rig.Equal(t, r.Run("", "heavy", "no-such-program").Code, 127)
	rig.Equal(t, r.Run("", "heavy").Code, 2)
	// One inside another has its slot already.
	rig.Equal(t, r.Run("", "heavy", os.Args[0], "heavy", "echo", "inner").Out, "inner\n")
	r.Config("heavy = -1\n")
	rig.Matches(t, r.Run("", "heavy", "true").Err, "heavy")
}

func TestWorkersAreToldOfHeavyCommands(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser")
	r.OK("", "wait", "parser")
	rig.Matches(t, r.Read("state/hench/parser/brief-1.md.sent"), `No one is at the keyboard[^\n]+\n\nOthers share this machine\. Put .\S+ heavy. in front[^\n]+doesn't go before a command that has a queue of its own`)
	r.Config("heavy = 0\n")
	r.OK("one", "start", "alone")
	r.OK("", "wait", "alone")
	rig.Equal(t, strings.Contains(r.Read("state/hench/alone/brief-1.md.sent"), "Others share"), false)
}
