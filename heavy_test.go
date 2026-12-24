package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/disk"
)

func TestHeavyCommandsShareTheSlots(t *testing.T) {
	r := newRig(t)
	r.config("heavy = 1\n")
	held, free := filepath.Join(r.root, "held"), filepath.Join(r.root, "free")
	// It leaves something running, which must not keep the slot.
	first := make(chan ran, 1)
	go func() {
		first <- r.run("", "heavy", "sh", "-c", `sleep 5 >/dev/null 2>&1 & touch "$0"; while [ ! -e "$1" ]; do sleep 0.05; done`, held, free)
	}()
	until(t, "the first", func() bool { return disk.IsFile(held) })
	second := make(chan ran, 1)
	go func() { second <- r.run("", "heavy", "--", "echo", "-n", "ran") }()
	select {
	case <-second:
		t.Fatal("the second didn't wait")
	case <-time.After(500 * time.Millisecond):
	}
	if err := os.WriteFile(free, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	equal(t, (<-first).code, 0)
	got := <-second
	equal(t, got.out, "ran")
	equal(t, got.err, "hench: waiting, 1 heavy commands are running\n")
}

func TestHeavyCommandIsLikeTheCommandItself(t *testing.T) {
	r := newRig(t)
	r.config("heavy = 1\n")
	equal(t, r.run("in", "heavy", "cat").out, "in")
	equal(t, r.run("", "heavy", "sh", "-c", "exit 7").code, 7)
	equal(t, r.run("", "heavy", "sh", "-c", "kill -TERM $$").code, 143)
	equal(t, r.run("", "heavy", "no-such-program").code, 127)
	equal(t, r.run("", "heavy").code, 2)
	// One inside another has its slot already.
	equal(t, r.run("", "heavy", os.Args[0], "heavy", "echo", "inner").out, "inner\n")
	r.config("heavy = -1\n")
	matches(t, r.run("", "heavy", "true").err, "heavy")
}

func TestWorkersAreToldOfHeavyCommands(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser")
	r.ok("", "wait", "parser")
	matches(t, r.read("state/hench/parser/brief-1.md.sent"), `No one is at the keyboard[^\n]+\n\nOthers share this machine\. Put .\S+ heavy. in front`)
	r.config("heavy = 0\n")
	r.ok("one", "start", "alone")
	r.ok("", "wait", "alone")
	equal(t, strings.Contains(r.read("state/hench/alone/brief-1.md.sent"), "Others share"), false)
}
