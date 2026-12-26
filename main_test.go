package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/tui"
	"github.com/umayr/hench/internal/worker"
)

func TestMain(m *testing.M) { rig.Main(m, main) }

// described is what --json prints of a worker.
type described struct {
	Name string
	Turn int
	worker.Result
	Agent, Model, Cwd, Log string
}

func TestWorkerStartsReportsAndResumesItsSession(t *testing.T) {
	r := rig.New(t)
	var started struct{ Pane string }
	_ = json.Unmarshal([]byte(r.OK("one", "start", "parser", "--model", "haiku", "--cwd", r.Root)), &started)
	rig.Equal(t, started.Pane, "pane")
	rig.Matches(t, r.Read("rex"), `run -b me --split=right --focus=false .* --label parser --cwd \S+ -- \S+ _view \S+/parser 1`)
	rig.Equal(t, r.OK("", "wait", "parser"), "parser: finished\n")
	rig.Equal(t, r.OK("", "report", "parser"), "did one\n")
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser", "--for", "1m")
	rig.Equal(t, r.OK("", "report", "parser"), "did two\n")
	calls := r.Calls()
	rig.Equal(t, len(calls), 2)
	rig.Matches(t, calls[0].After("--session-id"), `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	rig.Equal(t, calls[1].After("--resume"), calls[0].After("--session-id"))
	rig.Equal(t, calls[1].After("--model"), "haiku")
	rig.Equal(t, calls[1].Cwd, r.Root)
}

func TestLogIsACPAndTheAgentsOwnOutputIsKept(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser")
	r.OK("", "wait", "parser")
	var kinds []string
	for line := range strings.Lines(r.Read("state/hench/parser/log-1.jsonl")) {
		var n acp.Notification
		var u acp.Update
		if json.Unmarshal([]byte(line), &n) != nil || json.Unmarshal(n.Params.Update, &u) != nil || n.Method != "session/update" {
			t.Fatal(line)
		}
		kinds = append(kinds, u.Kind+" "+u.State)
	}
	rig.Equal(t, strings.Join(kinds, ", "), "state_update running, state_update idle")
	rig.Matches(t, r.Read("state/hench/parser/raw-1.jsonl"), `"type":"result"`)
}

func TestWorkerRunsWithoutAPane(t *testing.T) {
	r := rig.New(t)
	for name, try := range map[string]struct {
		env  []string
		flag []string
	}{
		"outside": {[]string{"REX_BLOCK=", "HC_TERMINAL_ID=", "TMUX="}, nil},
		"told":    {nil, []string{"--no-pane"}},
		"full":    {[]string{"FAIL=1"}, nil},
	} {
		got := r.RunWith(try.env, "one", append([]string{"start", name}, try.flag...)...)
		rig.Equal(t, got.Code, 0)
		rig.Matches(t, got.Out, `"pane":""`)
		rig.Equal(t, strings.Contains(got.Err, "could not open a pane, but full is running: no room"), name == "full")
		r.OK("", "wait", name)
	}
}

func TestPaneCommandComesFromTheSettings(t *testing.T) {
	r := rig.New(t)
	r.Config("[pane]\nopen = 'echo {name} in {cwd}; : {view}'\n")
	folder := filepath.Join(r.Root, "it's here")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	rig.Matches(t, r.OK("one", "start", "parser", "--cwd", folder), `"pane":"parser in \S+/it's here"`)
	r.Config("[pane]\ntmux = 'echo tmux {name}'\n")
	got := r.RunWith([]string{"REX_BLOCK=", "HC_TERMINAL_ID=", "TMUX=x"}, "one", "start", "third")
	rig.Matches(t, got.Out, `"pane":"tmux third"`)
	r.Config("[pane]\nopen = ''\n")
	rig.Matches(t, r.OK("one", "start", "other"), `"pane":""`)
}

func TestWatchingStartsNoPrograms(t *testing.T) {
	r := rig.New(t)
	r.OK("hold", "start", "parser", "--no-pane")
	rig.Until(t, "the agent", func() bool { return len(r.Read("calls")) > 0 })
	for _, args := range [][]string{{"attach", "parser"}, {"wait", "parser"}} {
		cmd := r.Command(nil, "", args...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for range 40 {
			time.Sleep(25 * time.Millisecond)
			if out, _ := exec.Command("pgrep", "-P", fmt.Sprint(cmd.Process.Pid)).Output(); len(out) > 0 {
				t.Fatalf("%v started %s", args, out)
			}
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func TestWorkerDoesNotInheritTheLeadsSession(t *testing.T) {
	r := rig.New(t)
	r.RunWith([]string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CODE_USE_VERTEX=1"}, "one", "start", "parser")
	r.OK("", "wait", "parser")
	call := r.Calls()[0]
	for variable, want := range map[string]bool{
		"REX_BLOCK": false, "CLAUDECODE": false, "CLAUDE_CODE_SESSION_ID": false, "CLAUDE_CODE_USE_VERTEX": true,
	} {
		if call.Has(variable) != want {
			t.Errorf("%s: %v", variable, !want)
		}
	}
}

func TestOneOfSeveralResumesGetsTheTurn(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser")
	r.OK("", "wait", "parser")
	codes := make(chan int)
	for range 5 {
		go func() { codes <- r.Run("hold", "resume", "parser").Code }()
	}
	sum := 0
	for range 5 {
		sum += <-codes
	}
	rig.Equal(t, sum, 4)
	rig.Until(t, "the agent", func() bool { return len(r.Calls()) == 2 })
	r.OK("", "stop", "parser")
	rig.Equal(t, len(r.Calls()), 2)
}

func TestWorkerIsNeverLostWhileItStarts(t *testing.T) {
	t.Parallel()
	w := &worker.Worker{Name: "parser", Dir: t.TempDir()}
	for turn := range 500 {
		files := w.Files(turn)
		_ = os.WriteFile(files.Brief, nil, 0o600)
		recorded := make(chan error)
		go func() { recorded <- proc.Record(files.Run, os.Getpid()) }()
		for waiting := true; waiting; {
			select {
			case err := <-recorded:
				rig.Equal(t, err, nil)
				waiting = false
			default:
			}
			r, err := w.Status(turn)
			rig.Equal(t, err, nil)
			rig.Equal(t, r.State, "running")
		}
	}
}

func TestFolderThatIsGoneIsAFailureThatSaysSo(t *testing.T) {
	r := rig.New(t)
	folder := filepath.Join(r.Root, "gone")
	_ = os.Mkdir(folder, 0o755)
	r.OK("one", "start", "parser", "--cwd", folder)
	r.OK("", "wait", "parser")
	_ = os.RemoveAll(folder)
	r.OK("two", "resume", "parser")
	rig.Equal(t, r.Run("", "wait", "parser").Code, 1)
	rig.Matches(t, r.OK("", "attach", "parser"), `could not run claude in`)
}

func TestAgentThatIsBeingUpdatedIsWaitedFor(t *testing.T) {
	r := rig.New(t)
	file := filepath.Join(r.Root, "bin/claude")
	path := []string{"PATH=" + filepath.Join(r.Root, "bin") + ":/usr/bin:/bin"}
	_ = os.Rename(file, file+".new")
	r.RunWith(path, "one", "start", "parser")
	time.Sleep(time.Second)
	_ = os.Rename(file+".new", file)
	rig.Equal(t, r.OK("", "wait", "parser"), "parser: finished\n")
	_ = os.Remove(file)
	r.RunWith(path, "two", "resume", "parser")
	rig.Matches(t, r.Run("", "wait", "parser").Out, `no result, could not run claude in \S+: .*not found`)
}

func TestAttachWithoutATerminalPrintsTheTurnOnceItEnded(t *testing.T) {
	r := rig.New(t)
	r.OK("noise", "start", "parser")
	rig.Matches(t, r.OK("", "attach", "parser"), `(?s)a warning.*✓ finished`)
}

func TestAttachShowsTheEarlierTurnsToo(t *testing.T) {
	r := rig.New(t)
	r.OK("noise", "start", "parser")
	r.OK("", "wait", "parser")
	r.OK("now the second", "resume", "parser")
	r.OK("", "wait", "parser")
	rig.Matches(t, r.OK("", "attach", "parser"), `(?s)Brief.*noise.*a warning.*Turn 2.*now the second.*✓ finished`)
	rig.Equal(t, r.OK("", "report", "parser"), "did now the second\n")
}

func TestStatusSaysWhatAWorkerIsDoing(t *testing.T) {
	r := rig.New(t)
	r.OK("busy", "start", "parser")
	rig.Until(t, "the second call", func() bool { return strings.Contains(r.Read("state/hench/parser/log-1.jsonl"), "go test") })
	rig.Matches(t, r.OK("", "status", "parser"),
		`^parser: running for \d+s · 2 tool calls, 1 failed\nnow, for \d+s: Bash: \$? ?go test \./\.\.\.\nlast message: Running the tests\.\n$`)
	var p tui.Progress
	_ = json.Unmarshal([]byte(r.OK("", "status", "parser", "--json")), &p)
	rig.Equal(t, p.Calls, 2)
	rig.Equal(t, p.Failed, 1)
	r.OK("", "stop", "parser")
	rig.Matches(t, r.OK("", "status", "parser"), `^parser: stopped in \d+s · 2 tool calls`)
	r.OK("one", "start", "other")
	r.OK("", "wait", "other")
	rig.Matches(t, r.OK("", "status", "parser", "other"), `(?m)^other: finished in \d+s · 11k tokens, 90% cached$`)
	rig.Matches(t, r.OK("", "report", "other", "--json"), `"usage":\{"input":10000,"cached":9000,"output":500\}`)
}

func TestWorkerAsksAndIsAnswered(t *testing.T) {
	r := rig.New(t)
	r.OK("the first half.\n\n**QUESTION:** Which port?\n\n- 80\n- 8080", "start", "parser")
	rig.Matches(t, r.Read("state/hench/parser/brief-1.md"), `8080$`)
	got := r.Run("", "wait", "parser")
	rig.Equal(t, got.Code, cli.ExitAsking)
	rig.Equal(t, got.Out, "parser: needs an answer\nWhich port?\n\n- 80\n- 8080\n")
	rig.Matches(t, r.OK("", "status", "parser"), `^parser: needs an answer after \d+s.*\nquestion: Which port\? - 80 - 8080\n$`)
	got = r.Run("", "report", "parser")
	rig.Equal(t, got.Code, cli.ExitAsking)
	rig.Matches(t, got.Out, `^did the first half`)
	rig.Matches(t, got.Err, `hench resume parser`)
	rig.Matches(t, r.Read("state/hench/parser/brief-1.md.sent"), `8080\n\nNo one is at the keyboard`)
	r.OK("fail", "start", "broken")
	r.Run("", "wait", "broken")
	rig.Equal(t, r.Run("", "wait", "parser", "broken").Code, cli.ExitFailed)
	rig.Equal(t, r.Run("", "wait", "broken", "parser").Code, cli.ExitFailed)
	r.OK("80", "resume", "parser")
	rig.Equal(t, r.OK("", "wait", "parser"), "parser: finished\n")
	last := r.Calls()[len(r.Calls())-1]
	rig.Equal(t, strings.TrimSpace(last.Brief), "80")
	rig.Equal(t, last.After("--resume") != "", true)
	rig.Equal(t, disk.IsFile(r.Dir+"/brief-2.md.sent"), false)
	// JSON has no room for a question.
	r.OK("QUESTION: what?", "start", "strict", "--schema", r.Write("schema.json", `{"type":"object"}`))
	rig.Equal(t, r.OK("", "wait", "strict"), "strict: finished\n")
	rig.Equal(t, strings.Contains(r.Read("state/hench/strict/brief-1.md.sent"), "No one is at the keyboard"), false)
}

func TestResumeCanChangeTheModel(t *testing.T) {
	r := rig.New(t)
	last := func(args ...string) rig.AgentCall {
		r.OK("more", append([]string{"resume"}, args...)...)
		r.OK("", "wait", args[0])
		return r.Calls()[len(r.Calls())-1]
	}
	r.OK("one", "start", "parser", "--model", "haiku", "--effort", "low")
	r.OK("", "wait", "parser")
	rig.Equal(t, last("parser").After("--effort"), "low")
	call := last("parser", "--model", "sonnet")
	rig.Equal(t, call.After("--model"), "sonnet")
	rig.Equal(t, call.After("--effort"), "")
	call = last("parser", "--effort", "high")
	rig.Equal(t, call.After("--model")+" "+call.After("--effort"), "sonnet high")

	r.Config("[agents.pi]\nprofiles = '" + r.Write("profiles.json", `{"defaultProfile":"small","profiles":{"small":{"model":"x/s","effort":"low"},"big":{"model":"x/b","effort":"high"}}}`) + "'\n")
	r.OK("one", "start", "p", "--agent", "pi")
	r.OK("", "wait", "p")
	call = last("p", "--model", "big")
	rig.Equal(t, call.After("--model")+" "+call.After("--thinking"), "x/b high")
	rig.Matches(t, r.Run("more", "resume", "p", "--model", "huge").Err, "not a worker profile")
	rig.Equal(t, last("p").After("--model"), "x/b")
}

func TestStatusWithoutNamesIsOfAllThatRun(t *testing.T) {
	r := rig.New(t)
	rig.Matches(t, r.Run("", "status").Err, "no worker is running")
	r.OK("one", "start", "done")
	r.OK("", "wait", "done")
	r.OK("hold", "start", "a")
	r.OK("hold", "start", "b")
	rig.Matches(t, r.OK("", "status"), `^a: running.*\n(.*\n)?b: running`)
}

func TestWaitTakesSeveralWorkers(t *testing.T) {
	r := rig.New(t)
	r.OK("hold", "start", "slow")
	r.OK("one", "start", "quick")
	rig.Equal(t, r.OK("", "wait", "slow", "quick", "--any", "--for", "20s"), "quick: finished\n")
	got := r.Run("", "wait", "slow", "quick", "--for", "100ms")
	rig.Equal(t, got.Code, cli.ExitRunning)
	rig.Matches(t, got.Out, `(?s)slow: .*running.*quick: finished`)
	r.OK("", "stop", "slow")
	got = r.Run("", "wait", "slow", "quick", "--json")
	rig.Equal(t, got.Code, cli.ExitFailed)
	var all []described
	_ = json.Unmarshal([]byte(got.Out), &all)
	rig.Equal(t, len(all), 2)
}

func TestBriefTheAgentNeverGotToIsSentAgain(t *testing.T) {
	r := rig.New(t)
	for _, agent := range []string{"claude", "pi", "new"} {
		before := len(r.Read("calls"))
		r.OK("hold", "start", agent, "--agent", agent)
		rig.Until(t, "the agent", func() bool { return strings.Contains(r.Read("calls")[before:], "hold") })
		r.OK("", "stop", agent)
		r.OK("two", "resume", agent)
		rig.Equal(t, r.OK("", "wait", agent), agent+": finished\n")
		rig.Matches(t, r.OK("", "report", agent), "^did hold\n\ntwo")
		// Now there is a session to go on with.
		r.OK("three", "resume", agent)
		r.OK("", "wait", agent)
		rig.Matches(t, r.OK("", "report", agent), "^did three\n$")
	}
	rig.Equal(t, strings.Count(r.Read("calls"), "session/new"), 2)
	calls := r.Calls()
	first, second, third := calls[0], calls[1], calls[2]
	rig.Equal(t, first.After("--session-id") != second.After("--session-id"), true)
	rig.Equal(t, third.After("--resume"), second.After("--session-id"))
}

func TestResumeThatCouldNotBeWrittenDoesNotCount(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser")
	r.OK("", "wait", "parser")
	self, _ := os.Executable()
	cmd := r.Command(nil, strings.Repeat("x", 100<<10), "resume", "parser")
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-c", "ulimit -f 8; exec '" + self + "' resume parser"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal(string(out))
	}
	r.OK("two", "resume", "parser")
	rig.Equal(t, r.OK("", "wait", "parser"), "parser: finished\n")
}

func TestWrongUseIsRefused(t *testing.T) {
	r := rig.New(t)
	rig.Matches(t, r.Run(" ", "start", "parser").Err, "standard input")
	r.OK("one", "start", "parser")
	rig.Matches(t, r.Run("one", "start", "parser").Err, "already exists")
	rig.Matches(t, r.Run("one", "start", "other", "--cwd", "nowhere").Err, "is not a folder")
	for _, args := range [][]string{
		{"start"}, {"start", "../x"}, {"list", "x"}, {"wait", "parser", "--nope"}, {"nope"}, {"wait", "parser", "--for", "soon"},
	} {
		if got := r.Run("one", args...); got.Code != cli.ExitUsage {
			t.Errorf("%v: exit %d, %s", args, got.Code, got.Err)
		}
	}
	rig.Matches(t, r.OK(""), "Usage: hench")
}

func TestSettings(t *testing.T) {
	r := rig.New(t)
	r.Config("agent = 'pi'\non_finish = 'echo $HENCH_NAME $HENCH_STATE > $HOME/told'\n[agents.pi]\nmodel = 'x/y'\n")
	r.OK("one", "start", "parser")
	rig.Until(t, "on_finish", func() bool { return r.Read("told") == "parser finished\n" })
	rig.Equal(t, r.Calls()[0].After("--model"), "x/y")
	rig.Matches(t, r.OK("", "config"), `(?s)# \S+/config.toml.*agent = 'pi'.*\[agents\.pi\]\nmodel = 'x/y'`)
	for text, want := range map[string]string{
		"nope = 1\n": "settings hench doesn't know", "agent = 'x'\n": "x is not one of", "agent = \n": "config.toml",
		"[view]\nrunning = 'red'\n": "not a colour", "keep_logs = 'x'\n": "not a duration",
		"[pane]\nclose_after = 'x'\n": "pane.close_after", "[agents.x]\nmodel = 'y'\n": "agents.x needs acp",
	} {
		r.Config(text)
		got := r.Run("one", "start", "other")
		rig.Equal(t, got.Code, 1)
		rig.Matches(t, got.Err, want)
	}
	// Bad settings don't keep anyone from a worker that's there.
	r.OK("", "wait", "parser")
}

func TestSkillIsPrinted(t *testing.T) {
	r := rig.New(t)
	rig.Matches(t, r.OK("", "skill"), `^---\nname: hench\n`)
}

func TestBrowserNeedsATerminal(t *testing.T) {
	r := rig.New(t)
	rig.Matches(t, r.Run("", "browse").Err, "needs a terminal")
}

func TestEffortIsListedAndInTheJSON(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser", "--effort", "high")
	r.OK("", "wait", "parser")
	r.OK("one", "start", "other")
	r.OK("", "wait", "other")
	for name, want := range map[string]string{"parser": "high", "other": ""} {
		for _, command := range []string{"wait", "report"} {
			rig.Matches(t, r.OK("", command, name, "--json"), `"model":"sonnet","effort":"`+want+`"`)
		}
	}
	rig.Matches(t, r.OK("", "list", "--json"), `"effort":"".*"effort":"high"`)
	rig.Matches(t, r.OK("", "list"), `claude  sonnet  \S+\nparser .*claude  sonnet high  \S+`)
}
