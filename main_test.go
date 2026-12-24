package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/worker"
)

// The test binary is also hench itself and the fake agents it runs.
func TestMain(m *testing.M) {
	switch os.Getenv("HENCH_TEST_AS") {
	case "hench":
		main()
	case "claude":
		fakeClaude()
	case "pi":
		fakePi()
	case "acp":
		fakeACP()
	default:
		os.Exit(m.Run())
	}
}

func say(value any) { fmt.Println(string(acp.Raw(value))) }

type object = map[string]any

// ownPart is a brief without what hench adds.
func ownPart(brief string) string {
	own, _, _ := strings.Cut(brief, "\n\n"+howToAsk)
	own = regexp.MustCompile(`\n\nOthers share this machine\.[^\n]*`).ReplaceAllString(own, "")
	return own
}

func noteCall() string {
	input, _ := io.ReadAll(os.Stdin)
	input = []byte(ownPart(string(input)))
	cwd, _ := os.Getwd()
	file, _ := os.OpenFile(os.Getenv("HENCH_TEST_CALLS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	fmt.Fprintln(file, string(acp.Raw(object{"args": os.Args[1:], "cwd": cwd, "env": os.Environ(), "brief": string(input)})))
	file.Close()
	return strings.TrimSpace(string(input))
}

// hold runs until the signal the real agent is stopped with.
func hold(stop os.Signal) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	for got := range signals {
		if got == stop {
			return
		}
	}
}

func fakeClaude() {
	brief := noteCall()
	end := func(bad bool, more object) {
		event := object{"type": "result", "subtype": "success", "is_error": bad, "result": "did " + brief, "usage": object{
			"input_tokens": 100, "cache_read_input_tokens": 9000, "cache_creation_input_tokens": 900, "output_tokens": 500,
		}}
		if bad {
			event["subtype"] = "broke"
		}
		for key, value := range more {
			event[key] = value
		}
		say(event)
	}
	switch brief {
	case "hold":
		hold(syscall.SIGINT)
		end(true, nil)
	case "busy":
		say(said(object{"type": "text", "text": "Running the\ntests."}))
		say(bash("1", "false"))
		say(refused("1", "no"))
		say(bash("2", "go test ./..."))
		hold(syscall.SIGINT)
		end(true, nil)
	case "crash":
		// Agents run each command in a process group of its own.
		child := exec.Command("sleep", "60")
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		_ = child.Start()
		_ = os.WriteFile("child", []byte(fmt.Sprint(child.Process.Pid)), 0o600)
		hold(syscall.SIGINT)
	case "leave a child":
		child := exec.Command("sleep", "60")
		child.Stdout = os.Stdout
		_ = child.Start()
		end(false, nil)
	case "noise":
		fmt.Fprintln(os.Stderr, "a warning")
		end(false, nil)
	default:
		more := object{}
		if slices.Contains(os.Args, "--json-schema") && brief != "prose" {
			more["structured_output"] = object{"n": 1}
		}
		end(brief == "fail", more)
	}
}

func fakePi() {
	brief := noteCall()
	fmt.Fprintln(os.Stderr, "Warning: No project session found with id x; creating a new session with that id.\na real problem")
	say(object{"type": "session"})
	if brief == "hold" {
		hold(syscall.SIGTERM)
		os.Exit(143)
	}
	message := object{"role": "assistant", "stopReason": "stop"}
	answer := "did " + brief
	if text, _, found := strings.Cut(brief, "\n\nYour last message must be only JSON"); found {
		answer = text
	}
	if brief == "fail" {
		message["stopReason"], message["errorMessage"] = "error", "no such model"
	} else {
		message["content"] = []object{{"type": "thinking", "thinking": "hm"}, {"type": "text", "text": answer}}
	}
	say(object{"type": "message_end", "message": object{"role": "user", "content": "plain text"}})
	say(object{"type": "message_end", "message": message})
	say(object{"type": "agent_settled", "aborted": false})
}

// fakeACP speaks version 2, or 1 when its first argument says so.
func fakeACP() {
	v1 := len(os.Args) > 1 && os.Args[1] == "v1"
	var mu sync.Mutex
	send := func(value object) {
		mu.Lock()
		defer mu.Unlock()
		value["jsonrpc"] = "2.0"
		say(value)
	}
	tell := func(session string, update object) {
		send(object{"method": "session/update", "params": object{"sessionId": session, "update": update}})
	}
	message := func(id, text string) object {
		return object{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": acp.Block{Type: "text", Text: text}}
	}
	state := func(state string, work ...object) object {
		if work == nil {
			work = []object{}
		}
		return object{"sessionUpdate": "state_update", "state": state, "stopReason": "end_turn", "background": work}
	}
	answers := make(chan json.RawMessage, 1)
	cancelled := make(chan struct{}, 1)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		file, _ := os.OpenFile(os.Getenv("HENCH_TEST_CALLS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		fmt.Fprintln(file, in.Text())
		file.Close()
		var ask struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []acp.Block
			}
		}
		_ = json.Unmarshal(in.Bytes(), &ask)
		id := ask.Params.SessionID
		reply := func(result object) { send(object{"id": ask.ID, "result": result}) }
		switch ask.Method {
		case "":
			answers <- ask.Result
		case "initialize":
			if v1 {
				reply(object{"protocolVersion": 1, "agentCapabilities": object{"loadSession": true}})
			} else {
				reply(object{"protocolVersion": 2, "info": object{}})
			}
		case "session/new":
			reply(object{"sessionId": "given", "configOptions": []object{
				{"configId": "llm", "category": "model"}, {"configId": "depth", "category": "thought_level"},
			}})
		case "session/load", "session/resume":
			tell(id, message("old", "history"))
			reply(object{})
		case "session/cancel":
			cancelled <- struct{}{}
		case "session/prompt":
			brief := ownPart(ask.Params.Prompt[0].Text)
			go func() {
				if v1 {
					tell(id, object{"sessionUpdate": "tool_call", "toolCallId": "1", "title": "ls", "kind": "execute", "status": "completed"})
					tell(id, object{"sessionUpdate": "agent_message_chunk", "content": acp.Block{Type: "text", Text: "did "}})
					tell(id, object{"sessionUpdate": "agent_message_chunk", "content": acp.Block{Type: "text", Text: brief}})
					reply(object{"stopReason": "end_turn"})
					return
				}
				reply(object{"messageId": "u"})
				tell(id, state("running"))
				switch brief {
				case "die":
					os.Exit(3)
				case "hold":
					<-cancelled
					end := state("idle")
					end["stopReason"] = "cancelled"
					tell(id, end)
					return
				case "ask":
					send(object{"id": 77, "method": "session/request_permission", "params": object{
						"sessionId": id, "title": "Run rm", "options": []object{
							{"optionId": "yes", "kind": "allow_once"}, {"optionId": "no", "kind": "reject_once"},
						},
					}})
					tell(id, message("a", string(<-answers)))
				case "forget":
					tell(id, message("a", "SERVING"))
					tell(id, state("idle", object{"type": "terminal", "terminalId": "t"}))
					return
				case "background":
					tell(id, message("a", "STARTED"))
					tell(id, state("idle", object{"type": "terminal", "terminalId": "t"}))
					time.Sleep(acpSettle + 500*time.Millisecond)
					tell(id, state("idle"))
					time.Sleep(300 * time.Millisecond)
					tell(id, state("running"))
					tell(id, message("b", "WOKEN"))
				default:
					tell("another", message("s", "a subagent's"))
					tell(id, message("a", "did "+brief))
				}
				tell(id, state("idle"))
			}()
		default:
			reply(object{})
		}
	}
}

// rig is a home with fake agents, a fake Rex and settings of its own.
type rig struct {
	t         *testing.T
	root, dir string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	return rigFor(t)
}

// rigHere is a rig whose home is this process's too, for what runs in a terminal.
func rigHere(t *testing.T) *rig {
	t.Helper()
	r := rigFor(t)
	for _, entry := range r.env() {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	return r
}

func rigFor(t *testing.T) *rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, root: root, dir: filepath.Join(root, "state/hench/parser")}
	self, _ := os.Executable()
	for _, name := range []string{"claude", "pi", "acp"} {
		r.write("bin/"+name, fmt.Sprintf("#!/bin/sh\nHENCH_TEST_AS=%s exec '%s' \"$@\"\n", name, self))
	}
	r.write("bin/rex", "#!/bin/sh\n[ -z \"$FAIL\" ] || { echo no room >&2; exit 1; }\necho \"$@\" >> $HOME/rex\necho '{\"block_ids\":[\"pane\"]}'\n")
	r.config("")
	t.Cleanup(func() {
		var all []described
		_ = json.Unmarshal([]byte(r.run("", "list", "--json").out), &all)
		for _, w := range all {
			if w.State == "running" || w.State == "lost" {
				r.run("", "stop", w.Name)
			}
		}
	})
	return r
}

const acpSettings = "[agents.new]\nacp = 'acp v2'\nmodel = 'big'\n[agents.new.options]\nmode = 'auto'\nfast = true\n[agents.old]\nacp = 'acp v1'\n[agents.free]\nacp = 'acp v2'\nallow = true\n"

func (r *rig) config(text string) { r.write("config/hench/config.toml", text+acpSettings) }

func (r *rig) write(name, text string) string {
	r.t.Helper()
	file := filepath.Join(r.root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
		r.t.Fatal(err)
	}
	return file
}

func (r *rig) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(r.root, name))
	return string(data)
}

func (r *rig) command(env []string, input string, args ...string) *exec.Cmd {
	self, _ := os.Executable()
	cmd := exec.Command(self, args...)
	cmd.Dir = r.root
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(append(os.Environ(), r.env()...), env...)
	return cmd
}

func (r *rig) env() []string {
	return []string{
		"HENCH_TEST_AS=hench", "HENCH_TEST_CALLS=" + filepath.Join(r.root, "calls"),
		"HOME=" + r.root, "CLAUDE_CONFIG_DIR=" + r.root, "PATH=" + filepath.Join(r.root, "bin") + ":" + os.Getenv("PATH"),
		"XDG_STATE_HOME=" + filepath.Join(r.root, "state"), "XDG_CONFIG_HOME=" + filepath.Join(r.root, "config"),
		"REX_BLOCK=me", "HENCH_HEAVY=", "PI_CODING_AGENT_DIR=",
	}
}

type ran struct {
	code     int
	out, err string
}

func (r *rig) runWith(env []string, input string, args ...string) ran {
	r.t.Helper()
	cmd := r.command(env, input, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		r.t.Fatal(err)
	}
	return ran{code: cmd.ProcessState.ExitCode(), out: out.String(), err: errs.String()}
}

func (r *rig) run(input string, args ...string) ran {
	r.t.Helper()
	return r.runWith(nil, input, args...)
}

// ok runs a command that must succeed and returns what it printed.
func (r *rig) ok(input string, args ...string) string {
	r.t.Helper()
	got := r.run(input, args...)
	if got.code != 0 {
		r.t.Fatalf("%v: exit %d\n%s%s", args, got.code, got.out, got.err)
	}
	return got.out
}

type agentCall struct {
	Args  []string
	Cwd   string
	Env   []string
	Brief string
}

func (c agentCall) after(flag string) string {
	if at := slices.Index(c.Args, flag); at >= 0 {
		return c.Args[at+1]
	}
	return ""
}

func (c agentCall) has(variable string) bool {
	// The last one wins, and an empty one is as good as none.
	value := ""
	for _, entry := range c.Env {
		if rest, found := strings.CutPrefix(entry, variable+"="); found {
			value = rest
		}
	}
	return value != ""
}

func (r *rig) calls() []agentCall {
	var all []agentCall
	for line := range strings.Lines(r.read("calls")) {
		var c agentCall
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, c)
	}
	return all
}

// end kills processes. To the kernel, 0 is everything in the caller's own group, such as
// the shell that runs the tests.
func end(t *testing.T, pids ...int) {
	t.Helper()
	if slices.Contains(pids, 0) {
		t.Fatal("no such process", pids)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// until waits for something the test doesn't control the timing of.
func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 500 {
		if done() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("gave up waiting for", what)
}

func equal[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func matches(t *testing.T, text, pattern string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(text) {
		t.Fatalf("%q doesn't match %s", text, pattern)
	}
}

func TestWorkerStartsReportsAndResumesItsSession(t *testing.T) {
	r := newRig(t)
	var started struct{ Pane string }
	_ = json.Unmarshal([]byte(r.ok("one", "start", "parser", "--model", "haiku", "--cwd", r.root)), &started)
	equal(t, started.Pane, "pane")
	matches(t, r.read("rex"), `run -b me --split=right --focus=false .* --label parser --cwd \S+ -- \S+ _view \S+/parser 1`)
	equal(t, r.ok("", "wait", "parser"), "parser: finished\n")
	equal(t, r.ok("", "report", "parser"), "did one\n")
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser", "--for", "1m")
	equal(t, r.ok("", "report", "parser"), "did two\n")
	calls := r.calls()
	equal(t, len(calls), 2)
	matches(t, calls[0].after("--session-id"), `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	equal(t, calls[1].after("--resume"), calls[0].after("--session-id"))
	equal(t, calls[1].after("--model"), "haiku")
	equal(t, calls[1].Cwd, r.root)
}

func TestLogIsACPAndTheAgentsOwnOutputIsKept(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser")
	r.ok("", "wait", "parser")
	var kinds []string
	for line := range strings.Lines(r.read("state/hench/parser/log-1.jsonl")) {
		var n acp.Notification
		var u acp.Update
		if json.Unmarshal([]byte(line), &n) != nil || json.Unmarshal(n.Params.Update, &u) != nil || n.Method != "session/update" {
			t.Fatal(line)
		}
		kinds = append(kinds, u.Kind+" "+u.State)
	}
	equal(t, strings.Join(kinds, ", "), "state_update running, state_update idle")
	matches(t, r.read("state/hench/parser/raw-1.jsonl"), `"type":"result"`)
}

func TestErrorResultIsAFailureThoughClaudeExitsWith0(t *testing.T) {
	r := newRig(t)
	r.ok("fail", "start", "parser")
	equal(t, r.run("", "wait", "parser").code, 1)
	got := r.run("", "report", "parser")
	equal(t, got.code, 1)
	matches(t, got.err, `parser failed \(broke\); log: \S+/log-1.jsonl`)
}

func TestWorkerRunsWithoutAPane(t *testing.T) {
	r := newRig(t)
	for name, try := range map[string]struct {
		env  []string
		flag []string
	}{
		"outside": {[]string{"REX_BLOCK=", "HC_TERMINAL_ID=", "TMUX="}, nil},
		"told":    {nil, []string{"--no-pane"}},
		"full":    {[]string{"FAIL=1"}, nil},
	} {
		got := r.runWith(try.env, "one", append([]string{"start", name}, try.flag...)...)
		equal(t, got.code, 0)
		matches(t, got.out, `"pane":""`)
		equal(t, strings.Contains(got.err, "could not open a pane, but full is running: no room"), name == "full")
		r.ok("", "wait", name)
	}
}

func TestPaneCommandComesFromTheSettings(t *testing.T) {
	r := newRig(t)
	r.config("[pane]\nopen = 'echo {name} in {cwd}; : {view}'\n")
	folder := filepath.Join(r.root, "it's here")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	matches(t, r.ok("one", "start", "parser", "--cwd", folder), `"pane":"parser in \S+/it's here"`)
	r.config("[pane]\ntmux = 'echo tmux {name}'\n")
	got := r.runWith([]string{"REX_BLOCK=", "HC_TERMINAL_ID=", "TMUX=x"}, "one", "start", "third")
	matches(t, got.out, `"pane":"tmux third"`)
	r.config("[pane]\nopen = ''\n")
	matches(t, r.ok("one", "start", "other"), `"pane":""`)
}

func TestRunningWorkerCannotBeResumedOrRemovedUntilStopped(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "done")
	r.ok("hold", "start", "parser")
	waited := r.run("", "wait", "parser", "--for", "900ms", "--json")
	equal(t, waited.code, 124)
	matches(t, waited.out, `"state":"running"`)
	matches(t, r.run("two", "resume", "parser").err, "still running")
	matches(t, r.run("", "rm", "done", "parser").err, "still running")
	r.ok("", "report", "done")
	matches(t, r.ok("", "list"), `done +finished +turn 1  claude  sonnet  \S+\nparser +running`)

	until(t, "the agent", func() bool { return len(r.read("calls")) > 0 && strings.Contains(r.read("calls"), `"hold"`) })
	equal(t, r.ok("", "stop", "parser"), "parser: stopped\n")
	equal(t, r.run("", "wait", "parser").code, 1)
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser")
	equal(t, r.ok("", "report", "parser"), "did hold\n\ntwo\n")
	r.ok("", "rm", "done", "parser")
	if _, err := os.Stat(r.dir); err == nil {
		t.Fatal("still there")
	}
	matches(t, r.run("", "rm", "..").err, "NAME must be")
	matches(t, r.run("", "rm", "nobody").err, "no worker named")
}

func TestStopKillsAnAgentThatDoesNotListen(t *testing.T) {
	if testing.Short() {
		t.Skip("takes as long as an agent is given to stop")
	}
	r := newRig(t)
	r.write("bin/claude", "#!/bin/sh\ntrap '' INT TERM\nsleep 60 &\necho up >&2\nwhile :; do sleep 1; done\n")
	r.ok("one", "start", "parser")
	until(t, "the agent", func() bool { return r.read("state/hench/parser/errors-1.txt") != "" })
	agent := proc.Recorded(filepath.Join(r.dir, "agent-1"))
	equal(t, r.ok("", "stop", "parser"), "parser: stopped\n")
	until(t, "its commands to go", func() bool { return syscall.Kill(-agent, 0) != nil })
}

func TestInstructionsOfParentFoldersAreFound(t *testing.T) {
	r := newRig(t)
	top := filepath.Join(r.root, "repo")
	deep := filepath.Join(top, "a/b")
	for _, name := range []string{"AGENTS.md", "repo/AGENTS.md", "repo/.git/HEAD", "repo/a/AGENTS.md", "repo/a/b/AGENTS.md"} {
		r.write(name, name)
	}
	equal(t, fmt.Sprint(agentsFiles(deep)), fmt.Sprintf("[%s/AGENTS.md %[1]s/a/AGENTS.md %[1]s/a/b/AGENTS.md]", top))
	// Claude reads these two itself.
	r.write("repo/a/CLAUDE.md", "See @AGENTS.md")
	if err := os.Symlink("AGENTS.md", filepath.Join(top, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	equal(t, fmt.Sprint(agentsFiles(deep)), fmt.Sprintf("[%s/AGENTS.md]", deep))
	r.write("other/x/file", "")
	equal(t, len(agentsFiles(filepath.Join(r.root, "other/x"))), 0)
}

// crash starts a worker with a command running and returns the pids of hench's own
// process, the agent and the command.
func (r *rig) crash() (run, agent, child int) {
	r.t.Helper()
	r.ok("crash", "start", "parser")
	until(r.t, "the command", func() bool { return r.read("child") != "" && r.read("state/hench/parser/agent-1") != "" })
	pid := func(name string) int {
		var n int
		_, _ = fmt.Sscan(r.read(name), &n)
		return n
	}
	return pid("state/hench/parser/run-1"), pid("state/hench/parser/agent-1"), pid("child")
}

func TestCommandsOfAKilledAgentAreEnded(t *testing.T) {
	r := newRig(t)
	_, agent, child := r.crash()
	time.Sleep(proc.FamilyEvery + 500*time.Millisecond)
	end(t, agent)
	got := r.run("", "wait", "parser", "--for", "20s")
	equal(t, got.out, "parser: no result, killed by SIGKILL\n")
	equal(t, proc.StartTime(child), 0)
}

func TestKilledHenchIsNoticedAndItsAgentCanBeStopped(t *testing.T) {
	r := newRig(t)
	run, agent, child := r.crash()
	end(t, run)
	got := r.run("", "wait", "parser", "--for", "20s")
	equal(t, got.code, exitFailed)
	matches(t, got.out, "hench's own process was killed, but the agent still runs")
	matches(t, r.run("two", "resume", "parser").err, "still running")
	matches(t, r.run("", "rm", "parser").err, "still running")
	r.ok("", "stop", "parser")
	equal(t, proc.StartTime(agent)+proc.StartTime(child), 0)
	r.ok("two", "resume", "parser")
	equal(t, r.ok("", "wait", "parser", "--for", "20s"), "parser: finished\n")
}

func TestStopEndsWhatTheAgentLeftRunning(t *testing.T) {
	r := newRig(t)
	r.write("bin/claude", "#!/bin/sh\nsleep 60 &\necho up >&2\ntrap 'exit 0' INT\nwhile :; do sleep 0.1; done\n")
	r.ok("one", "start", "parser")
	until(t, "the agent", func() bool { return r.read("state/hench/parser/errors-1.txt") != "" })
	agent := proc.Recorded(filepath.Join(r.dir, "agent-1"))
	r.ok("", "stop", "parser")
	until(t, "its command to go", func() bool { return syscall.Kill(-agent, 0) != nil })
}

func TestCommandLeftBehindDoesNotHoldTheTurn(t *testing.T) {
	r := newRig(t)
	r.ok("leave a child", "start", "parser")
	t.Cleanup(func() {
		// Nothing stops what an agent leaves running on purpose.
		data := strings.Fields(r.read("state/hench/parser/agent-1"))
		_ = exec.Command("kill", "--", "-"+data[0]).Run()
	})
	equal(t, r.ok("", "wait", "parser", "--for", "20s"), "parser: finished\n")
}

func TestWatchingStartsNoPrograms(t *testing.T) {
	r := newRig(t)
	r.ok("hold", "start", "parser", "--no-pane")
	until(t, "the agent", func() bool { return len(r.read("calls")) > 0 })
	for _, args := range [][]string{{"attach", "parser"}, {"wait", "parser"}} {
		cmd := r.command(nil, "", args...)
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

func TestSchemaMakesTheReportJSON(t *testing.T) {
	r := newRig(t)
	schema := r.write("schema.json", `{ "type": "object", "required": ["n"] }`)
	r.ok("one", "start", "parser", "--schema", schema)
	r.ok("", "wait", "parser")
	equal(t, r.ok("", "report", "parser"), "{\n  \"n\": 1\n}\n")
	matches(t, r.ok("", "report", "parser", "--json"), `"state":"finished".*"data":\{"n":1\}`)
	r.ok("prose", "resume", "parser")
	matches(t, r.run("", "wait", "parser").out, noMatch)
	for _, call := range r.calls() {
		matches(t, call.after("--json-schema"), `^\{\s*"type": "object"`)
	}
	// Pi has no option for it, so it's asked, and its answer checked.
	for answer, data := range map[string]string{
		`{"n":2}`: `"data":{"n":2}`, "Here:\n```json\n{\"n\":3}\n```": `"data":{"n":3}`, `{"m":1}`: noMatch, "none": noMatch,
	} {
		name := fmt.Sprintf("pi-%x", answer)
		r.ok(answer, "start", name, "--agent", "pi", "--schema", schema)
		if got := r.run("", "wait", name, "--json").out; !strings.Contains(got, data) {
			t.Fatalf("%s: %s", answer, got)
		}
	}
	r.write("schema.json", `{"type": 5}`)
	equal(t, r.run("one", "start", "other", "--schema", schema).code, 1)
	matches(t, r.run("", "report", "other").err, "no worker named")
}

func TestLightWorkerKeepsTheRules(t *testing.T) {
	r := newRig(t)
	r.write("settings.json", `{"autoMode":{"deny":["x"]},"permissions":{"deny":["y"]},"sandbox":{"enabled":true},"env":{"TOKEN":"secret"},"hooks":{"z":[]}}`)
	r.write("rules/style.md", "my style")
	r.write("CLAUDE.md", "my own rules") // The rig's home is also its Claude folder.
	r.write("AGENTS.md", "rules")
	r.ok("one", "start", "parser", "--light")
	r.ok("", "wait", "parser")
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser")
	r.ok("one", "start", "full")
	r.ok("", "wait", "full")
	calls := r.calls()
	for _, call := range calls[:2] {
		equal(t, call.after("--settings"), `{"autoMode":{"deny":["x"]},"permissions":{"deny":["y"]},"sandbox":{"enabled":true}}`)
		equal(t, slices.Contains(call.Env, "TOKEN=secret"), true)
		equal(t, strings.Contains(strings.Join(call.Args, " "), "secret"), false)
		rules := r.read(strings.TrimPrefix(call.after("--append-system-prompt-file"), r.root))
		matches(t, rules, `(?s)my own rules.*my style.*Instructions from \S+/AGENTS.md:\n\nrules`)
		equal(t, slices.Contains(call.Args, "--strict-mcp-config"), true)
	}
	equal(t, slices.Contains(calls[2].Args, "--setting-sources"), false)
	// Claude reads the user's own itself then, but not AGENTS.md.
	equal(t, r.read("state/hench/full/rules.md"), "Instructions from "+filepath.Join(r.root, "AGENTS.md")+":\n\nrules\n\n")
	r.config("[agents.claude]\nlight = true\n")
	for name, flags := range map[string][]string{"set": nil, "unset": {"--no-light"}} {
		r.ok("one", append([]string{"start", name}, flags...)...)
		r.ok("", "wait", name)
		calls := r.calls()
		equal(t, slices.Contains(calls[len(calls)-1].Args, "--setting-sources"), name == "set")
	}
}

func TestWorkerDoesNotInheritTheLeadsSession(t *testing.T) {
	r := newRig(t)
	r.runWith([]string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CODE_USE_VERTEX=1"}, "one", "start", "parser")
	r.ok("", "wait", "parser")
	call := r.calls()[0]
	for variable, want := range map[string]bool{
		"REX_BLOCK": false, "CLAUDECODE": false, "CLAUDE_CODE_SESSION_ID": false, "CLAUDE_CODE_USE_VERTEX": true,
	} {
		if call.has(variable) != want {
			t.Errorf("%s: %v", variable, !want)
		}
	}
}

func TestOneOfSeveralResumesGetsTheTurn(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser")
	r.ok("", "wait", "parser")
	codes := make(chan int)
	for range 5 {
		go func() { codes <- r.run("hold", "resume", "parser").code }()
	}
	sum := 0
	for range 5 {
		sum += <-codes
	}
	equal(t, sum, 4)
	until(t, "the agent", func() bool { return len(r.calls()) == 2 })
	r.ok("", "stop", "parser")
	equal(t, len(r.calls()), 2)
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
				equal(t, err, nil)
				waiting = false
			default:
			}
			r, err := w.Status(turn)
			equal(t, err, nil)
			equal(t, r.State, "running")
		}
	}
}

func TestFolderThatIsGoneIsAFailureThatSaysSo(t *testing.T) {
	r := newRig(t)
	folder := filepath.Join(r.root, "gone")
	_ = os.Mkdir(folder, 0o755)
	r.ok("one", "start", "parser", "--cwd", folder)
	r.ok("", "wait", "parser")
	_ = os.RemoveAll(folder)
	r.ok("two", "resume", "parser")
	equal(t, r.run("", "wait", "parser").code, 1)
	matches(t, r.ok("", "attach", "parser"), `could not run claude in`)
}

func TestAgentThatIsBeingUpdatedIsWaitedFor(t *testing.T) {
	r := newRig(t)
	file := filepath.Join(r.root, "bin/claude")
	path := []string{"PATH=" + filepath.Join(r.root, "bin") + ":/usr/bin:/bin"}
	_ = os.Rename(file, file+".new")
	r.runWith(path, "one", "start", "parser")
	time.Sleep(time.Second)
	_ = os.Rename(file+".new", file)
	equal(t, r.ok("", "wait", "parser"), "parser: finished\n")
	_ = os.Remove(file)
	r.runWith(path, "two", "resume", "parser")
	matches(t, r.run("", "wait", "parser").out, `no result, could not run claude in \S+: .*not found`)
}

func TestPiWorker(t *testing.T) {
	r := newRig(t)
	r.write("profiles.json", `{"defaultProfile":"economy","profiles":{"economy":{"model":"claude-bridge/small","effort":"low"},"standard":{"model":"claude-bridge/medium","effort":"high"}}}`)
	r.config("[agents.pi]\nprofiles = '~/profiles.json'\n")
	r.ok("one", "start", "parser", "--agent", "pi", "--model", "standard")
	r.ok("", "wait", "parser")
	shown := r.ok("", "attach", "parser")
	// These come through different pipes, in either order.
	matches(t, shown, "a real problem")
	matches(t, shown, `(?s)did one.*✓ finished in \d+s`)
	equal(t, strings.Contains(shown, "No project session"), false)
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser")
	equal(t, r.ok("", "report", "parser"), "did two\n")
	calls := r.calls()
	for _, call := range calls {
		equal(t, call.after("--session-id"), calls[0].after("--session-id"))
		equal(t, call.after("--model")+" "+call.after("--thinking"), "claude-bridge/medium high")
		equal(t, call.has("PI_SUBAGENT_CHILD"), true)
	}
	// Pi exits with 0 when the model fails.
	r.ok("fail", "resume", "parser")
	equal(t, r.run("", "wait", "parser").out, "parser: no such model\n")
	r.ok("again", "resume", "parser")
	matches(t, r.ok("", "wait", "parser"), "finished")
	r.ok("hold", "resume", "parser")
	until(t, "the agent", func() bool { return len(r.calls()) == 5 })
	equal(t, r.ok("", "stop", "parser"), "parser: stopped\n")

	matches(t, r.run("one", "start", "x", "--agent", "pi", "--model", "anthropic/y").err, `not a worker profile; there are: economy, standard`)
	matches(t, r.run("one", "start", "x", "--agent", "pi", "--effort", "high").err, "comes from its profile")
	matches(t, r.run("one", "start", "x", "--agent", "nope").err, `nope is not one of: claude, free, new, old, pi`)
	// Without its provider, a light Pi would quietly use another model.
	r.ok("one", "start", "light", "--agent", "pi", "--light")
	matches(t, r.run("", "wait", "light").out, "needs the pi-claude-bridge Pi package")
	r.write(".pi/agent/npm/node_modules/pi-claude-bridge/package.json", `{"pi":{"extensions":["src/index.ts"]}}`)
	r.ok("one", "resume", "light")
	r.ok("", "wait", "light")
	matches(t, r.calls()[5].after("-e"), `pi-claude-bridge/src/index.ts$`)
}

func TestACPWorker(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser", "--agent", "new")
	r.ok("", "wait", "parser")
	equal(t, r.ok("", "report", "parser"), "did one\n")
	sent := r.read("calls")
	for _, want := range []string{
		`"configId":"llm","sessionId":"given","type":"id","value":"big"`,
		`"configId":"mode","sessionId":"given","type":"id","value":"auto"`,
		`"configId":"fast","sessionId":"given","type":"boolean","value":true`,
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("%s not in %s", want, sent)
		}
	}
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser")
	matches(t, r.read("calls"), `"method":"session/resume","params":\{[^}]*"sessionId":"given"`)
	matches(t, r.ok("", "attach", "parser"), "did two")
	equal(t, strings.Contains(r.ok("", "attach", "parser"), "history"), false)
}

func TestACPWorkerWaitsForWorkInTheBackground(t *testing.T) {
	r := newRig(t)
	r.ok("background", "start", "parser", "--agent", "new")
	equal(t, r.ok("", "wait", "parser", "--for", "30s"), "parser: finished\n")
	equal(t, r.ok("", "report", "parser"), "WOKEN\n")
}

func TestACPTurnEndsThoughSomethingWasForgottenInTheBackground(t *testing.T) {
	r := newRig(t)
	r.config("[agents.short]\nacp = 'acp v2'\nbackground_limit = '1s'\n")
	r.ok("forget", "start", "parser", "--agent", "short")
	equal(t, r.ok("", "wait", "parser", "--for", "20s"), "parser: finished\n")
	matches(t, r.ok("", "attach", "parser"), `(?s)SERVING.*left something running in the background for 1s`)
	r.config("[agents.short]\nacp = 'acp v2'\nbackground_limit = 'x'\n")
	matches(t, r.run("one", "start", "other").err, "agents.short: background_limit")
}

func TestACPTakesEffortButNotLight(t *testing.T) {
	r := newRig(t)
	matches(t, r.run("one", "start", "parser", "--agent", "new", "--light").err, "new has no --light")
	r.ok("one", "start", "parser", "--agent", "new", "--effort", "high")
	r.ok("", "wait", "parser")
	matches(t, r.read("calls"), `"configId":"depth","sessionId":"given","type":"id","value":"high"`)
}

func TestACPPermissionIsRefusedUnlessAllowed(t *testing.T) {
	r := newRig(t)
	for agent, want := range map[string]string{"new": `"optionId":"no".*"denied":\["Run rm"\]`, "free": `"optionId":"yes".*"denied":\[\]`} {
		r.ok("ask", "start", agent, "--agent", agent)
		matches(t, strings.ReplaceAll(r.ok("", "wait", agent, "--json"), `\"`, `"`), want)
	}
}

func TestACPWorkerStopsAndFailsLikeOthers(t *testing.T) {
	r := newRig(t)
	r.ok("hold", "start", "parser", "--agent", "new")
	until(t, "the prompt", func() bool { return strings.Contains(r.read("calls"), "session/prompt") })
	equal(t, r.ok("", "stop", "parser"), "parser: stopped\n")
	r.ok("die", "start", "other", "--agent", "new")
	equal(t, r.run("", "wait", "other").out, "other: no result, exit 3\n")
}

func TestACPVersion1(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser", "--agent", "old")
	r.ok("", "wait", "parser")
	equal(t, r.ok("", "report", "parser"), "did one\n")
	matches(t, r.ok("", "attach", "parser"), `(?s)✓ Run.*ls.*did one.*speaks ACP version 1`)
	matches(t, r.read("state/hench/parser/log-1.jsonl"), `"messageId":"message-1"`)
	r.ok("two", "resume", "parser")
	r.ok("", "wait", "parser")
	matches(t, r.read("calls"), `"method":"session/load"`)
	equal(t, r.ok("", "report", "parser"), "did two\n")
}

func TestAttachWithoutATerminalPrintsTheTurnOnceItEnded(t *testing.T) {
	r := newRig(t)
	r.ok("noise", "start", "parser")
	matches(t, r.ok("", "attach", "parser"), `(?s)a warning.*✓ finished`)
}

func TestAttachShowsTheEarlierTurnsToo(t *testing.T) {
	r := newRig(t)
	r.ok("noise", "start", "parser")
	r.ok("", "wait", "parser")
	r.ok("now the second", "resume", "parser")
	r.ok("", "wait", "parser")
	matches(t, r.ok("", "attach", "parser"), `(?s)Brief.*noise.*a warning.*Turn 2.*now the second.*✓ finished`)
	equal(t, r.ok("", "report", "parser"), "did now the second\n")
}

func TestStatusSaysWhatAWorkerIsDoing(t *testing.T) {
	r := newRig(t)
	r.ok("busy", "start", "parser")
	until(t, "the second call", func() bool { return strings.Contains(r.read("state/hench/parser/log-1.jsonl"), "go test") })
	matches(t, r.ok("", "status", "parser"),
		`^parser: running for \d+s · 2 tool calls, 1 failed\nnow, for \d+s: Bash: \$? ?go test \./\.\.\.\nlast message: Running the tests\.\n$`)
	var p progress
	_ = json.Unmarshal([]byte(r.ok("", "status", "parser", "--json")), &p)
	equal(t, p.Calls, 2)
	equal(t, p.Failed, 1)
	r.ok("", "stop", "parser")
	matches(t, r.ok("", "status", "parser"), `^parser: stopped in \d+s · 2 tool calls`)
	r.ok("one", "start", "other")
	r.ok("", "wait", "other")
	matches(t, r.ok("", "status", "parser", "other"), `(?m)^other: finished in \d+s · 11k tokens, 90% cached$`)
	matches(t, r.ok("", "report", "other", "--json"), `"usage":\{"input":10000,"cached":9000,"output":500\}`)
}

func TestWorkerAsksAndIsAnswered(t *testing.T) {
	r := newRig(t)
	r.ok("the first half.\n\n**QUESTION:** Which port?\n\n- 80\n- 8080", "start", "parser")
	matches(t, r.read("state/hench/parser/brief-1.md"), `8080$`)
	got := r.run("", "wait", "parser")
	equal(t, got.code, exitAsking)
	equal(t, got.out, "parser: needs an answer\nWhich port?\n\n- 80\n- 8080\n")
	matches(t, r.ok("", "status", "parser"), `^parser: needs an answer after \d+s.*\nquestion: Which port\? - 80 - 8080\n$`)
	got = r.run("", "report", "parser")
	equal(t, got.code, exitAsking)
	matches(t, got.out, `^did the first half`)
	matches(t, got.err, `hench resume parser`)
	matches(t, r.read("state/hench/parser/brief-1.md.sent"), `8080\n\nNo one is at the keyboard`)
	r.ok("fail", "start", "broken")
	r.run("", "wait", "broken")
	equal(t, r.run("", "wait", "parser", "broken").code, exitFailed)
	equal(t, r.run("", "wait", "broken", "parser").code, exitFailed)
	r.ok("80", "resume", "parser")
	equal(t, r.ok("", "wait", "parser"), "parser: finished\n")
	last := r.calls()[len(r.calls())-1]
	equal(t, strings.TrimSpace(last.Brief), "80")
	equal(t, last.after("--resume") != "", true)
	equal(t, disk.IsFile(r.dir+"/brief-2.md.sent"), false)
	// JSON has no room for a question.
	r.ok("QUESTION: what?", "start", "strict", "--schema", r.write("schema.json", `{"type":"object"}`))
	equal(t, r.ok("", "wait", "strict"), "strict: finished\n")
	equal(t, strings.Contains(r.read("state/hench/strict/brief-1.md.sent"), "No one is at the keyboard"), false)
}

func TestQuestionIsTheEndOfAReport(t *testing.T) {
	for report, want := range map[string]string{
		"Done.": "", "The QUESTION: line is parsed.": "", "QUESTION:": "",
		"QUESTION: a?\nThen.\nQUESTION: b?\n":   "b?",
		"Half done.\n\n## QUESTION: Which one?": "Which one?",
	} {
		equal(t, questionIn(report), want)
	}
}

func TestTurnThatTakesTooLongIsStopped(t *testing.T) {
	r := newRig(t)
	for _, agent := range []string{"claude", "pi", "new"} {
		r.ok("hold", "start", agent, "--agent", agent, "--limit", "1s")
		got := r.run("", "wait", agent, "--for", "20s")
		equal(t, got.code, exitFailed)
		equal(t, got.out, agent+": reached its limit of 1s\n")
	}
	// It stays for later turns, until it's changed.
	r.ok("busy", "start", "again", "--limit", "1s")
	r.run("", "wait", "again", "--for", "20s")
	r.ok("busy", "resume", "again")
	matches(t, r.run("", "wait", "again", "--for", "20s").out, "limit of 1s")
	r.ok("busy", "resume", "again", "--limit", "0")
	equal(t, r.run("", "wait", "again", "--for", "2s").code, exitRunning)
	r.ok("", "stop", "again")
	equal(t, r.run("two", "start", "x", "--limit", "soon").code, exitUsage)
}

func TestResumeCanChangeTheModel(t *testing.T) {
	r := newRig(t)
	last := func(args ...string) agentCall {
		r.ok("more", append([]string{"resume"}, args...)...)
		r.ok("", "wait", args[0])
		return r.calls()[len(r.calls())-1]
	}
	r.ok("one", "start", "parser", "--model", "haiku", "--effort", "low")
	r.ok("", "wait", "parser")
	equal(t, last("parser").after("--effort"), "low")
	call := last("parser", "--model", "sonnet")
	equal(t, call.after("--model"), "sonnet")
	equal(t, call.after("--effort"), "")
	call = last("parser", "--effort", "high")
	equal(t, call.after("--model")+" "+call.after("--effort"), "sonnet high")

	r.config("[agents.pi]\nprofiles = '" + r.write("profiles.json", `{"defaultProfile":"small","profiles":{"small":{"model":"x/s","effort":"low"},"big":{"model":"x/b","effort":"high"}}}`) + "'\n")
	r.ok("one", "start", "p", "--agent", "pi")
	r.ok("", "wait", "p")
	call = last("p", "--model", "big")
	equal(t, call.after("--model")+" "+call.after("--thinking"), "x/b high")
	matches(t, r.run("more", "resume", "p", "--model", "huge").err, "not a worker profile")
	equal(t, last("p").after("--model"), "x/b")
}

func TestStatusWithoutNamesIsOfAllThatRun(t *testing.T) {
	r := newRig(t)
	matches(t, r.run("", "status").err, "no worker is running")
	r.ok("one", "start", "done")
	r.ok("", "wait", "done")
	r.ok("hold", "start", "a")
	r.ok("hold", "start", "b")
	matches(t, r.ok("", "status"), `^a: running.*\n(.*\n)?b: running`)
}

func TestWaitTakesSeveralWorkers(t *testing.T) {
	r := newRig(t)
	r.ok("hold", "start", "slow")
	r.ok("one", "start", "quick")
	equal(t, r.ok("", "wait", "slow", "quick", "--any", "--for", "20s"), "quick: finished\n")
	got := r.run("", "wait", "slow", "quick", "--for", "100ms")
	equal(t, got.code, exitRunning)
	matches(t, got.out, `(?s)slow: .*running.*quick: finished`)
	r.ok("", "stop", "slow")
	got = r.run("", "wait", "slow", "quick", "--json")
	equal(t, got.code, exitFailed)
	var all []described
	_ = json.Unmarshal([]byte(got.out), &all)
	equal(t, len(all), 2)
}

func (r *rig) git(dir string, args ...string) string {
	r.t.Helper()
	settings := []string{"-c", "user.name=x", "-c", "user.email=x@x", "-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}
	out, err := exec.Command("git", append(append(settings, "-C", dir), args...)...).Output()
	if err != nil {
		r.t.Fatal(args, err)
	}
	return strings.TrimSpace(string(out))
}

// repo makes a repository with one commit.
func (r *rig) repo(name string) string {
	r.t.Helper()
	dir := filepath.Join(r.root, name)
	r.write(name+"/file", "a")
	r.git(dir, "init", "-q", "-b", "main")
	r.git(dir, "add", ".")
	r.git(dir, "commit", "-q", "-m", "first")
	return dir
}

func TestRemovingSeveralWorkersLosesNoCommits(t *testing.T) {
	r := newRig(t)
	repo := r.repo("repo")
	r.ok("one", "start", "a", "--worktree", "--cwd", repo)
	a := filepath.Join(repo, ".worktree/a")
	r.write("repo/.worktree/a/new", "b")
	r.git(a, "add", ".")
	r.git(a, "commit", "-q", "-m", "second")
	r.ok("one", "start", "b", "--worktree", "--cwd", a)
	r.ok("", "wait", "a", "b")
	matches(t, r.run("", "rm", "a", "b").err, "1 commit.*nothing was deleted")
	// Kept on b, it isn't lost with a.
	r.ok("", "rm", "a")
	matches(t, r.run("", "rm", "b").err, "1 commit")
	r.git(repo, "merge", "-q", "b")
	r.ok("", "rm", "b")
}

func TestWorkerWithASlowWorktreeIsRunningFromTheStart(t *testing.T) {
	r := newRig(t)
	repo := r.repo("repo")
	r.write("repo/.git/hooks/post-checkout", "#!/bin/sh\nsleep 6\n")
	r.ok("hold", "start", "parser", "--worktree", "--cwd", repo)
	equal(t, r.run("", "wait", "parser", "--for", "0s").code, exitRunning)
	matches(t, r.run("", "rm", "parser").err, "still running")
}

func TestWorktreeOfASubmoduleIsBesideItsFiles(t *testing.T) {
	r := newRig(t)
	part, whole := r.repo("part"), r.repo("whole")
	r.git(whole, "submodule", "--quiet", "add", part, "mod")
	r.ok("one", "start", "parser", "--worktree", "--cwd", filepath.Join(whole, "mod"))
	r.ok("", "wait", "parser")
	equal(t, r.calls()[0].Cwd, filepath.Join(whole, "mod/.worktree/parser"))
	r.ok("", "rm", "parser")
}

func TestWorktreeWithSubmodulesIsOnlyRemovedWhenNothingIsLost(t *testing.T) {
	r := newRig(t)
	part, whole := r.repo("part"), r.repo("whole")
	r.write("part/.gitignore", "junk\n")
	r.git(part, "add", ".")
	r.git(part, "commit", "-q", "-m", "second")
	r.git(whole, "submodule", "--quiet", "add", part, "mod")
	r.git(whole, "commit", "-q", "-m", "second")
	r.ok("one", "start", "parser", "--worktree", "--cwd", whole)
	r.ok("", "wait", "parser")
	made := filepath.Join(whole, ".worktree/parser")
	mod := filepath.Join(made, "mod")
	r.git(made, "submodule", "--quiet", "update", "--init")
	r.git(whole, "config", "diff.ignoreSubmodules", "all")

	r.write("whole/.worktree/parser/mod/junk", "x")
	matches(t, r.run("", "rm", "parser").err, "git ignores in .*mod/junk")
	r.write("whole/.worktree/parser/mod/new", "x")
	matches(t, r.run("", "rm", "parser", "--ignored").err, "uncommitted changes in .*/mod;")
	r.git(mod, "checkout", "-q", "-b", "mine")
	r.git(mod, "add", ".")
	r.git(mod, "commit", "-q", "-m", "third")
	r.git(mod, "checkout", "-q", "--detach", "HEAD~1")
	matches(t, r.run("", "rm", "parser", "--ignored").err, `1 commit\(s\) in .*/mod that aren't pushed`)
	r.git(mod, "push", "-q", "origin", "mine")
	r.ok("", "rm", "parser", "--ignored")
	_, err := os.Stat(made)
	equal(t, os.IsNotExist(err), true)
	equal(t, r.git(whole, "branch", "--list", "parser"), "")
}

func TestWorkerCanBeRemovedAfterItsRepository(t *testing.T) {
	r := newRig(t)
	repo := r.repo("repo")
	r.ok("one", "start", "parser", "--worktree", "--cwd", repo)
	r.ok("", "wait", "parser")
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	r.ok("", "rm", "parser")
}

func TestBriefTheAgentNeverGotToIsSentAgain(t *testing.T) {
	r := newRig(t)
	for _, agent := range []string{"claude", "pi", "new"} {
		before := len(r.read("calls"))
		r.ok("hold", "start", agent, "--agent", agent)
		until(t, "the agent", func() bool { return strings.Contains(r.read("calls")[before:], "hold") })
		r.ok("", "stop", agent)
		r.ok("two", "resume", agent)
		equal(t, r.ok("", "wait", agent), agent+": finished\n")
		matches(t, r.ok("", "report", agent), "^did hold\n\ntwo")
		// Now there is a session to go on with.
		r.ok("three", "resume", agent)
		r.ok("", "wait", agent)
		matches(t, r.ok("", "report", agent), "^did three\n$")
	}
	equal(t, strings.Count(r.read("calls"), "session/new"), 2)
	calls := r.calls()
	first, second, third := calls[0], calls[1], calls[2]
	equal(t, first.after("--session-id") != second.after("--session-id"), true)
	equal(t, third.after("--resume"), second.after("--session-id"))
}

func TestResumeThatCouldNotBeWrittenDoesNotCount(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "parser")
	r.ok("", "wait", "parser")
	self, _ := os.Executable()
	cmd := r.command(nil, strings.Repeat("x", 100<<10), "resume", "parser")
	cmd.Path, cmd.Args = "/bin/sh", []string{"sh", "-c", "ulimit -f 8; exec '" + self + "' resume parser"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal(string(out))
	}
	r.ok("two", "resume", "parser")
	equal(t, r.ok("", "wait", "parser"), "parser: finished\n")
}

func TestCommandLeftByAKilledHenchAndAgentCanBeStopped(t *testing.T) {
	r := newRig(t)
	run, agent, child := r.crash()
	until(t, "the note", func() bool { return strings.Contains(r.read("state/hench/parser/family-1"), fmt.Sprint(child)) })
	end(t, run, agent)
	until(t, "their end", func() bool { return proc.StartTime(run)+proc.StartTime(agent) == 0 })
	matches(t, r.run("", "wait", "parser").out, "a command it started still runs")
	matches(t, r.run("", "rm", "parser").err, "still running")
	equal(t, r.ok("", "stop", "parser"), "parser: ended without a result\n")
	equal(t, proc.StartTime(child), 0)
	r.ok("", "rm", "parser")
}

func TestWorktreeIsMadeAndOnlyRemovedWhenNothingIsLost(t *testing.T) {
	r := newRig(t)
	repo := filepath.Join(r.root, "repo")
	run := r.git
	r.write("repo/sub/file", "a")
	run(repo, "init", "-q", "-b", "main")
	run(repo, "add", ".")
	run(repo, "commit", "-q", "-m", "first")
	made := filepath.Join(repo, ".worktree/parser")

	r.ok("one", "start", "parser", "--worktree", "--cwd", filepath.Join(repo, "sub"))
	r.ok("", "wait", "parser")
	equal(t, r.calls()[0].Cwd, filepath.Join(made, "sub"))
	equal(t, run(made, "branch", "--show-current"), "parser")
	// The branch is taken, and the refused worker leaves nothing behind.
	run(repo, "branch", "taken")
	matches(t, r.run("one", "start", "taken", "--worktree", "--cwd", repo).err, "already exists")
	matches(t, r.run("", "report", "taken").err, "no worker")

	r.write("repo/.git/info/exclude", ".worktree\nresults\n")
	r.write("repo/.worktree/parser/results/data", "c")
	matches(t, r.run("", "rm", "parser").err, `files that git ignores in \S+: results/; nothing was deleted.*--ignored`)
	r.write("repo/.worktree/parser/new", "b")
	run(repo, "config", "status.showUntrackedFiles", "no")
	matches(t, r.run("", "rm", "parser", "--ignored").err, "uncommitted changes")
	matches(t, r.run("", "rm", "parser").err, "uncommitted changes in .*nothing was deleted")
	run(made, "add", ".")
	run(made, "commit", "-q", "-m", "second")
	matches(t, r.run("", "rm", "parser").err, `1 commit\(s\) on parser that no branch you keep has`)
	run(made, "checkout", "-q", "--detach")
	run(made, "branch", "-q", "-D", "parser")
	matches(t, r.run("", "rm", "parser").err, "1 commit")
	run(repo, "merge", "-q", run(made, "rev-parse", "HEAD"))
	matches(t, r.run("", "rm", "parser").err, "git ignores")
	r.ok("", "rm", "parser", "--ignored")
	equal(t, strings.Contains(run(repo, "worktree", "list"), "parser"), false)

	r.ok("one", "start", "parser", "--worktree", "--cwd", repo)
	r.ok("", "wait", "parser")
	r.ok("", "rm", "parser", "--keep-worktree")
	equal(t, run(made, "branch", "--show-current"), "parser")
	matches(t, r.run("one", "start", "nogit", "--worktree").err, "not a git repository")
}

func TestWorkerGetsOnlyUsefulTools(t *testing.T) {
	r := newRig(t)
	r.ok("one", "start", "full")
	r.ok("", "wait", "full")
	r.ok("one", "start", "light", "--light")
	r.ok("", "wait", "light")
	r.config("[agents.claude]\ntools = ['default']\n")
	r.ok("one", "start", "all", "--light")
	r.ok("", "wait", "all")
	calls := r.calls()
	matches(t, calls[0].after("--disallowedTools"), `^Task,.*Workflow$`)
	equal(t, calls[1].after("--tools"), claudeTools)
	equal(t, calls[2].after("--tools"), "default")
}

func TestWrongUseIsRefused(t *testing.T) {
	r := newRig(t)
	matches(t, r.run(" ", "start", "parser").err, "standard input")
	r.ok("one", "start", "parser")
	matches(t, r.run("one", "start", "parser").err, "already exists")
	matches(t, r.run("one", "start", "other", "--cwd", "nowhere").err, "is not a folder")
	for _, args := range [][]string{
		{"start"}, {"start", "../x"}, {"list", "x"}, {"wait", "parser", "--nope"}, {"nope"}, {"wait", "parser", "--for", "soon"},
	} {
		if got := r.run("one", args...); got.code != exitUsage {
			t.Errorf("%v: exit %d, %s", args, got.code, got.err)
		}
	}
	matches(t, r.ok(""), "Usage: hench")
}

func TestSettings(t *testing.T) {
	r := newRig(t)
	r.config("agent = 'pi'\non_finish = 'echo $HENCH_NAME $HENCH_STATE > $HOME/told'\n[agents.pi]\nmodel = 'x/y'\n")
	r.ok("one", "start", "parser")
	until(t, "on_finish", func() bool { return r.read("told") == "parser finished\n" })
	equal(t, r.calls()[0].after("--model"), "x/y")
	matches(t, r.ok("", "config"), `(?s)# \S+/config.toml.*agent = 'pi'.*\[agents\.pi\]\nmodel = 'x/y'`)
	for text, want := range map[string]string{
		"nope = 1\n": "settings hench doesn't know", "agent = 'x'\n": "x is not one of", "agent = \n": "config.toml",
		"[view]\nrunning = 'red'\n": "not a colour", "keep_logs = 'x'\n": "not a duration",
		"[pane]\nclose_after = 'x'\n": "pane.close_after", "[agents.x]\nmodel = 'y'\n": "agents.x needs acp",
	} {
		r.config(text)
		got := r.run("one", "start", "other")
		equal(t, got.code, 1)
		matches(t, got.err, want)
	}
	// Bad settings don't keep anyone from a worker that's there.
	r.ok("", "wait", "parser")
}

func TestKeepLogsDeletesOldWorkersOnly(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"old", "recent"} {
		r.ok("one", "start", name)
		r.ok("", "wait", name)
	}
	r.write("state/hench/.DS_Store", "Finder's")
	r.ok("hold", "start", "lost")
	files := (&worker.Worker{Dir: filepath.Join(r.root, "state/hench/lost")}).Files(1)
	until(t, "the agent", func() bool { return proc.Recorded(files.Agent) != 0 })
	end(t, proc.Recorded(files.Run), proc.Recorded(files.Agent))
	past := time.Now().Add(-48 * time.Hour)
	until(t, "the end", func() bool { return strings.Contains(r.run("", "wait", "lost", "--for", "0s").out, "ended") })
	if err := os.Chtimes(filepath.Join(r.root, "state/hench/lost/log-1.jsonl"), past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(r.root, "state/hench/old/result-1.json"), past, past); err != nil {
		t.Fatal(err)
	}
	r.ok("one", "start", "parser")
	matches(t, r.ok("", "list"), `(?s)old.*parser.*recent`)
	r.config("keep_logs = '1d'\n")
	r.ok("one", "start", "another")
	matches(t, r.ok("", "list"), `^another.*\nparser.*\nrecent.*\n$`)
}

func TestSkillIsPrinted(t *testing.T) {
	r := newRig(t)
	matches(t, r.ok("", "skill"), `^---\nname: hench\n`)
}

func TestDurations(t *testing.T) {
	for text, want := range map[string]time.Duration{"1h30m": 90 * time.Minute, "1.5s": 1500 * time.Millisecond, "14d": 14 * 24 * time.Hour} {
		if got, err := config.ParseDuration(text); err != nil || got != want {
			t.Errorf("%s: %v %v", text, got, err)
		}
	}
	for _, text := range []string{"", "soon", "5", "-1s"} {
		if _, err := config.ParseDuration(text); err == nil {
			t.Errorf("%q passed", text)
		}
	}
}
