package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// underHeavy marks the commands of one that has a slot, so that a heavy command
// inside another doesn't wait for a second.
const underHeavy = "HENCH_HEAVY"

// howToHeavy is sent with a worker's first brief. Workers don't see each other, so
// each would otherwise use the machine as if it were alone.
const howToHeavy = `Others share this machine. Put ` + "`%s heavy`" + ` in front of every command that builds, compiles, tests or runs a browser, small ones too, such as ` + "`%[1]s heavy go test ./...`" + `. It waits until few enough run, so give such a command the longest timeout you can.`

type heavyCmd struct {
	Command []string `arg:"" passthrough:"" name:"command" help:"The command and its arguments."`
}

func (h heavyCmd) Run(c *config) error {
	command := h.Command
	if command[0] == "--" {
		command = command[1:]
	}
	if len(command) == 0 {
		return usageError("give the command to run")
	}
	if c.Heavy > 0 && os.Getenv(underHeavy) == "" {
		slot, err := takeSlot(c.Heavy)
		if err != nil {
			return err
		}
		// Go keeps the file from the command, so that something it leaves running
		// doesn't keep the slot.
		defer slot.Close()
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), underHeavy+"=1")
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "hench: %v\n", err)
		return exitError(127) // As a shell does.
	}
	// Whoever is at the keyboard goes first. It fails when it already is as low.
	_ = unix.Setpriority(unix.PRIO_PROCESS, cmd.Process.Pid, 10)
	go func() {
		for got := range signals {
			// A terminal sends ctrl+c to the command too.
			if got != syscall.SIGINT || !term.IsTerminal(os.Stdin.Fd()) {
				_ = cmd.Process.Signal(got)
			}
		}
	}()
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return exitError(128 + int(status.Signal()))
	}
	return exitError(exit.ExitCode())
}

// takeSlot waits for one of the slots all of the user's sessions share. A slot is a
// locked file, which the system unlocks however its holder ends.
func takeSlot(slots int) (*os.File, error) {
	dir := filepath.Join(stateRoot(), ".heavy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for told := false; ; time.Sleep(200 * time.Millisecond) {
		for i := range slots {
			slot, err := os.OpenFile(filepath.Join(dir, fmt.Sprint(i+1)), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				return nil, err
			}
			err = syscall.Flock(int(slot.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				return slot, nil
			}
			slot.Close()
			if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
				return nil, err
			}
		}
		if !told {
			fmt.Fprintf(os.Stderr, "hench: waiting, %d heavy commands are running\n", slots)
			told = true
		}
	}
}
