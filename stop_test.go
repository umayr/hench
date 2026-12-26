package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/rig"
)

func TestRunningWorkerCannotBeResumedOrRemovedUntilStopped(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "done")
	r.OK("hold", "start", "parser")
	waited := r.Run("", "wait", "parser", "--for", "900ms", "--json")
	rig.Equal(t, waited.Code, 124)
	rig.Matches(t, waited.Out, `"state":"running"`)
	rig.Matches(t, r.Run("two", "resume", "parser").Err, "still running")
	rig.Matches(t, r.Run("", "rm", "done", "parser").Err, "still running")
	r.OK("", "report", "done")
	rig.Matches(t, r.OK("", "list"), `done +finished +turn 1  claude  sonnet  \S+\nparser +running`)

	rig.Until(t, "the agent", func() bool { return len(r.Read("calls")) > 0 && strings.Contains(r.Read("calls"), `"hold"`) })
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: stopped\n")
	rig.Equal(t, r.Run("", "wait", "parser").Code, 1)
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser")
	rig.Equal(t, r.OK("", "report", "parser"), "did hold\n\ntwo\n")
	r.OK("", "rm", "done", "parser")
	if _, err := os.Stat(r.Dir); err == nil {
		t.Fatal("still there")
	}
	rig.Matches(t, r.Run("", "rm", "..").Err, "NAME must be")
	rig.Matches(t, r.Run("", "rm", "nobody").Err, "no worker named")
}

func TestStopTakesSeveralNames(t *testing.T) {
	r := rig.New(t)
	// Told to stop, each waits for the other to be told too, so one that's stopped
	// after the other never sees both.
	r.Write("bin/claude", `#!/bin/sh
trap 'touch "$HOME/told-$$"; while [ $(ls "$HOME"/told-* | wc -l) -lt 2 ]; do sleep 0.1; done; touch "$HOME/together-$$"; exit 0' INT
echo up >&2
while :; do sleep 0.1; done
`)
	r.OK("one", "start", "parser")
	r.OK("one", "start", "lexer")
	rig.Until(t, "the agents", func() bool {
		return r.Read("state/hench/parser/errors-1.txt") != "" && r.Read("state/hench/lexer/errors-1.txt") != ""
	})

	got := r.Run("", "stop", "parser", "nobody", "lexer")
	rig.Equal(t, got.Code, cli.ExitFailed)
	rig.Equal(t, got.Out, "")
	rig.Matches(t, got.Err, "no worker named nobody")
	rig.Equal(t, r.Run("", "wait", "parser", "lexer", "--for", "500ms").Code, cli.ExitRunning)

	rig.Equal(t, r.OK("", "stop", "parser", "lexer", "parser"), "parser: stopped\nlexer: stopped\n")
	together, err := filepath.Glob(filepath.Join(r.Root, "together-*"))
	rig.Equal(t, err, nil)
	rig.Equal(t, len(together), 2)
}

func TestStopSaysWhatItCannotStopAndGoesOn(t *testing.T) {
	r := rig.New(t)
	for _, name := range []string{"parser", "broken", "lexer"} {
		r.OK("one", "start", name)
		r.OK("", "wait", name)
	}
	r.Write("state/hench/broken/result-1.json", "not JSON")
	got := r.Run("", "stop", "parser", "broken", "lexer")
	rig.Equal(t, got.Code, cli.ExitFailed)
	rig.Equal(t, got.Out, "parser: finished\nlexer: finished\n")
	rig.Matches(t, got.Err, "broken/result-1.json")
}

func TestStopKillsAnAgentThatDoesNotListen(t *testing.T) {
	if testing.Short() {
		t.Skip("takes as long as an agent is given to stop")
	}
	r := rig.New(t)
	r.Write("bin/claude", "#!/bin/sh\ntrap '' INT TERM\nsleep 60 &\necho up >&2\nwhile :; do sleep 1; done\n")
	r.OK("one", "start", "parser")
	rig.Until(t, "the agent", func() bool { return r.Read("state/hench/parser/errors-1.txt") != "" })
	agent := proc.Recorded(filepath.Join(r.Dir, "agent-1"))
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: stopped\n")
	rig.Until(t, "its commands to go", func() bool { return syscall.Kill(-agent, 0) != nil })
}

func TestCommandsOfAKilledAgentAreEnded(t *testing.T) {
	r := rig.New(t)
	_, agent, child := r.Crash()
	time.Sleep(proc.FamilyEvery + 500*time.Millisecond)
	rig.End(t, agent)
	got := r.Run("", "wait", "parser", "--for", "20s")
	rig.Equal(t, got.Out, "parser: no result, killed by SIGKILL\n")
	rig.Equal(t, proc.StartTime(child), 0)
}

func TestKilledHenchIsNoticedAndItsAgentCanBeStopped(t *testing.T) {
	r := rig.New(t)
	run, agent, child := r.Crash()
	rig.End(t, run)
	got := r.Run("", "wait", "parser", "--for", "20s")
	rig.Equal(t, got.Code, cli.ExitFailed)
	rig.Matches(t, got.Out, "hench's own process was killed, but the agent still runs")
	rig.Matches(t, r.Run("two", "resume", "parser").Err, "still running")
	rig.Matches(t, r.Run("", "rm", "parser").Err, "still running")
	r.OK("", "stop", "parser")
	rig.Equal(t, proc.StartTime(agent)+proc.StartTime(child), 0)
	r.OK("two", "resume", "parser")
	rig.Equal(t, r.OK("", "wait", "parser", "--for", "20s"), "parser: finished\n")
}

func TestStopEndsWhatTheAgentLeftRunning(t *testing.T) {
	r := rig.New(t)
	r.Write("bin/claude", "#!/bin/sh\nsleep 60 &\necho up >&2\ntrap 'exit 0' INT\nwhile :; do sleep 0.1; done\n")
	r.OK("one", "start", "parser")
	rig.Until(t, "the agent", func() bool { return r.Read("state/hench/parser/errors-1.txt") != "" })
	agent := proc.Recorded(filepath.Join(r.Dir, "agent-1"))
	r.OK("", "stop", "parser")
	rig.Until(t, "its command to go", func() bool { return syscall.Kill(-agent, 0) != nil })
}

func TestCommandLeftBehindDoesNotHoldTheTurn(t *testing.T) {
	r := rig.New(t)
	r.OK("leave a child", "start", "parser")
	t.Cleanup(func() {
		// Nothing stops what an agent leaves running on purpose.
		data := strings.Fields(r.Read("state/hench/parser/agent-1"))
		_ = exec.Command("kill", "--", "-"+data[0]).Run()
	})
	rig.Equal(t, r.OK("", "wait", "parser", "--for", "20s"), "parser: finished\n")
}

func TestCommandLeftByAKilledHenchAndAgentCanBeStopped(t *testing.T) {
	r := rig.New(t)
	run, agent, child := r.Crash()
	rig.Until(t, "the note", func() bool { return strings.Contains(r.Read("state/hench/parser/family-1"), fmt.Sprint(child)) })
	rig.End(t, run, agent)
	rig.Until(t, "their end", func() bool { return proc.StartTime(run)+proc.StartTime(agent) == 0 })
	rig.Matches(t, r.Run("", "wait", "parser").Out, "a command it started still runs")
	rig.Matches(t, r.Run("", "rm", "parser").Err, "still running")
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: ended without a result\n")
	rig.Equal(t, proc.StartTime(child), 0)
	r.OK("", "rm", "parser")
}

func TestTurnThatTakesTooLongIsStopped(t *testing.T) {
	r := rig.New(t)
	for _, agent := range []string{"claude", "pi", "new"} {
		r.OK("hold", "start", agent, "--agent", agent, "--limit", "1s")
		got := r.Run("", "wait", agent, "--for", "20s")
		rig.Equal(t, got.Code, cli.ExitFailed)
		rig.Equal(t, got.Out, agent+": reached its limit of 1s\n")
	}
	// It stays for later turns, until it's changed.
	r.OK("busy", "start", "again", "--limit", "1s")
	r.Run("", "wait", "again", "--for", "20s")
	r.OK("busy", "resume", "again")
	rig.Matches(t, r.Run("", "wait", "again", "--for", "20s").Out, "limit of 1s")
	r.OK("busy", "resume", "again", "--limit", "0")
	rig.Equal(t, r.Run("", "wait", "again", "--for", "2s").Code, cli.ExitRunning)
	r.OK("", "stop", "again")
	rig.Equal(t, r.Run("two", "start", "x", "--limit", "soon").Code, cli.ExitUsage)
}

// Claude says that all went well while a command it left runs on, and exits with 0 when
// it's stopped then.
func TestTurnThatWasCutOffIsNotFinished(t *testing.T) {
	r := rig.New(t)
	r.Write("bin/claude", `#!/bin/sh
trap 'exit 0' INT
printf '%s\n' '{"type":"result","subtype":"success","result":"half done\nQUESTION: go on?"}'
echo up >&2
while :; do sleep 0.1; done
`)
	// The limit counts from the turn's start, and on a busy machine the agent may take
	// longer than that to get going. Such a try shows nothing, so the next gets longer.
	var got rig.Ran
	var limit string
	for seconds := 3; ; seconds *= 2 {
		limit = fmt.Sprintf("%ds", seconds)
		r.OK("one", "start", "parser", "--limit", limit)
		got = r.Run("", "wait", "parser", "--for", "40s", "--json")
		if strings.Contains(r.Read("state/hench/parser/errors-1.txt"), "up\n") || seconds >= 24 {
			break
		}
		r.OK("", "rm", "parser")
	}
	rig.Equal(t, got.Code, cli.ExitFailed)
	rig.Matches(t, got.Out, `"ok":false,"state":"failed","reason":"reached its limit of `+limit+`"`)
	rig.Equal(t, strings.Contains(got.Out, `"question"`), false)
	rig.Matches(t, r.Run("", "report", "parser").Out, "^half done")

	r.OK("two", "resume", "parser", "--limit", "0")
	rig.Until(t, "the agent", func() bool { return r.Read("state/hench/parser/errors-2.txt") != "" })
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: stopped\n")
	rig.Matches(t, r.Run("", "report", "parser").Out, "^half done")
}

func TestStopAfterTheAgentEndedChangesNothing(t *testing.T) {
	r := rig.New(t)
	// What it leaves holds its output open, so hench isn't done when the agent is.
	r.Write("bin/claude", `#!/bin/sh
printf '%s\n' '{"type":"result","subtype":"success","result":"done"}'
sleep 5 &
`)
	r.OK("one", "start", "parser")
	rig.Until(t, "the agent's end", func() bool {
		return r.Read("state/hench/parser/agent-1") != "" && proc.Recorded(filepath.Join(r.Dir, "agent-1")) == 0
	})
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: finished\n")
}
