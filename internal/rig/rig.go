// Package rig is what the tests run hench in: a home with fake agents, a fake terminal and
// settings of its own.
package rig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Main runs a package's tests. The test binary is also the fake agents and, for what the
// tests start, hench itself.
func Main(m *testing.M, hench func()) {
	switch os.Getenv("HENCH_TEST_AS") {
	case "hench":
		hench()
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

// Rig is one such home.
type Rig struct {
	t     *testing.T
	hench string // The program.
	Root  string // The home folder.
	Dir   string // Where the worker named parser is.
}

// New is a rig for a test that runs beside others. Its hench is this test binary, so the
// package needs a TestMain that calls Main with all of hench.
func New(t *testing.T) *Rig {
	t.Helper()
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return rigWith(t, self)
}

// Here is a rig whose home is this process's too, for what runs in a terminal. It builds
// hench, since the package that's tested can't have all of it. What the test itself
// launches is this test binary, so TestMain has to run turns.
func Here(t *testing.T) *Rig {
	t.Helper()
	hench := filepath.Join(t.TempDir(), "hench")
	if out, err := exec.Command("go", "build", "-o", hench, "github.com/umayr/hench").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r := rigWith(t, hench)
	for _, entry := range r.env() {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	return r
}

func rigWith(t *testing.T, hench string) *Rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &Rig{t: t, hench: hench, Root: root, Dir: filepath.Join(root, "state/hench/parser")}
	self, _ := os.Executable()
	for _, name := range []string{"claude", "pi", "acp"} {
		r.Write("bin/"+name, fmt.Sprintf("#!/bin/sh\nHENCH_TEST_AS=%s exec '%s' \"$@\"\n", name, self))
	}
	r.Write("bin/rex", "#!/bin/sh\n[ -z \"$FAIL\" ] || { echo no room >&2; exit 1; }\necho \"$@\" >> $HOME/rex\necho '{\"block_ids\":[\"pane\"]}'\n")
	r.Config("")
	t.Cleanup(func() {
		var all []struct{ Name, State string }
		_ = json.Unmarshal([]byte(r.Run("", "list", "--json").Out), &all)
		for _, w := range all {
			if w.State == "running" || w.State == "lost" {
				r.Run("", "stop", w.Name)
			}
		}
	})
	return r
}

const acpSettings = "[agents.new]\nacp = 'acp v2'\nmodel = 'big'\n[agents.new.options]\nmode = 'auto'\nfast = true\n[agents.old]\nacp = 'acp v1'\n[agents.free]\nacp = 'acp v2'\nallow = true\n"

// Config replaces the settings.
func (r *Rig) Config(text string) { r.Write("config/hench/config.toml", text+acpSettings) }

// Write makes a file in the home folder, which can also be run.
func (r *Rig) Write(name, text string) string {
	r.t.Helper()
	file := filepath.Join(r.Root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o755); err != nil {
		r.t.Fatal(err)
	}
	return file
}

// Read is what a file in the home folder has, or nothing.
func (r *Rig) Read(name string) string {
	data, _ := os.ReadFile(filepath.Join(r.Root, name))
	return string(data)
}

// Command is hench with arguments, more variables than the rig's own and an input.
func (r *Rig) Command(env []string, input string, args ...string) *exec.Cmd {
	cmd := exec.Command(r.hench, args...)
	cmd.Dir = r.Root
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(append(os.Environ(), r.env()...), env...)
	return cmd
}

func (r *Rig) env() []string {
	return []string{
		"HENCH_TEST_AS=hench", "HENCH_TEST_CALLS=" + filepath.Join(r.Root, "calls"),
		"HOME=" + r.Root, "CLAUDE_CONFIG_DIR=" + r.Root, "PATH=" + filepath.Join(r.Root, "bin") + ":" + os.Getenv("PATH"),
		"XDG_STATE_HOME=" + filepath.Join(r.Root, "state"), "XDG_CONFIG_HOME=" + filepath.Join(r.Root, "config"),
		"REX_BLOCK=me", "HENCH_HEAVY=", "PI_CODING_AGENT_DIR=",
	}
}

// Ran is what became of a command.
type Ran struct {
	Code     int
	Out, Err string
}

// RunWith runs hench with more variables than the rig's own.
func (r *Rig) RunWith(env []string, input string, args ...string) Ran {
	r.t.Helper()
	cmd := r.Command(env, input, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		r.t.Fatal(err)
	}
	return Ran{Code: cmd.ProcessState.ExitCode(), Out: out.String(), Err: errs.String()}
}

// Run runs hench.
func (r *Rig) Run(input string, args ...string) Ran {
	r.t.Helper()
	return r.RunWith(nil, input, args...)
}

// OK runs a command that must succeed and returns what it printed.
func (r *Rig) OK(input string, args ...string) string {
	r.t.Helper()
	got := r.Run(input, args...)
	if got.Code != 0 {
		r.t.Fatalf("%v: exit %d\n%s%s", args, got.Code, got.Out, got.Err)
	}
	return got.Out
}

// AgentCall is how hench ran an agent.
type AgentCall struct {
	Args  []string
	Cwd   string
	Env   []string
	Brief string
}

// After is the argument that follows a flag.
func (c AgentCall) After(flag string) string {
	if at := slices.Index(c.Args, flag); at >= 0 {
		return c.Args[at+1]
	}
	return ""
}

// Has says whether a variable was set to anything.
func (c AgentCall) Has(variable string) bool {
	// The last one wins, and an empty one is as good as none.
	value := ""
	for _, entry := range c.Env {
		if rest, found := strings.CutPrefix(entry, variable+"="); found {
			value = rest
		}
	}
	return value != ""
}

// Calls are the agents' runs so far.
func (r *Rig) Calls() []AgentCall {
	var all []AgentCall
	for line := range strings.Lines(r.Read("calls")) {
		var c AgentCall
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			r.t.Fatal(err)
		}
		all = append(all, c)
	}
	return all
}

// Crash starts a worker with a command running and returns the pids of hench's own
// process, the agent and the command.
func (r *Rig) Crash() (run, agent, child int) {
	r.t.Helper()
	r.OK("crash", "start", "parser")
	Until(r.t, "the command", func() bool { return r.Read("child") != "" && r.Read("state/hench/parser/agent-1") != "" })
	pid := func(name string) int {
		var n int
		_, _ = fmt.Sscan(r.Read(name), &n)
		return n
	}
	return pid("state/hench/parser/run-1"), pid("state/hench/parser/agent-1"), pid("child")
}

// Git runs git in a folder, without the user's settings on signing.
func (r *Rig) Git(dir string, args ...string) string {
	r.t.Helper()
	settings := []string{"-c", "user.name=x", "-c", "user.email=x@x", "-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}
	out, err := exec.Command("git", append(append(settings, "-C", dir), args...)...).Output()
	if err != nil {
		r.t.Fatal(args, err)
	}
	return strings.TrimSpace(string(out))
}

// Repo makes a repository with one commit.
func (r *Rig) Repo(name string) string {
	r.t.Helper()
	dir := filepath.Join(r.Root, name)
	r.Write(name+"/file", "a")
	r.Git(dir, "init", "-q", "-b", "main")
	r.Git(dir, "add", ".")
	r.Git(dir, "commit", "-q", "-m", "first")
	return dir
}

// History lists the folders of deleted workers.
func (r *Rig) History() []string {
	found, _ := filepath.Glob(filepath.Join(r.Root, "state/hench/.history/*"))
	return found
}

// End kills processes. To the kernel, 0 is everything in the caller's own group, such as
// the shell that runs the tests.
func End(t *testing.T, pids ...int) {
	t.Helper()
	if slices.Contains(pids, 0) {
		t.Fatal("no such process", pids)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// Until waits for something the test doesn't control the timing of.
func Until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 500 {
		if done() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("gave up waiting for", what)
}

// Equal fails the test unless got is want.
func Equal[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

// Same fails the test unless got has just the lines wanted.
func Same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Matches fails the test unless the pattern is in text.
func Matches(t *testing.T, text, pattern string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(text) {
		t.Fatalf("%q doesn't match %s", text, pattern)
	}
}
