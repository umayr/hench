package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/agent"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// perform runs what an update asked for, with programs that take the terminal over, and
// gives the first message that comes back.
func perform(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("there's nothing to do")
	}
	msg := cmd()
	v := reflect.ValueOf(msg)
	if v.Kind() != reflect.Struct || v.Type().Name() != "execMsg" {
		return msg
	}
	// Bubble Tea keeps this message to itself, so its program is run by one.
	got := make(chan tea.Msg, 1)
	null, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	defer null.Close()
	p := tea.NewProgram(&runner{cmd: func() tea.Msg { return msg }, got: got}, tea.WithInput(strings.NewReader("")), tea.WithOutput(null), tea.WithoutSignals())
	if _, err := p.Run(); err != nil {
		t.Fatal(err)
	}
	return <-got
}

type runner struct {
	cmd tea.Cmd
	got chan tea.Msg
}

func (r *runner) Init() tea.Cmd  { return r.cmd }
func (r *runner) View() tea.View { return tea.NewView("") }
func (r *runner) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case noteMsg, pickedMsg, draftMsg:
		r.got <- msg
		return r, tea.Quit
	}
	return r, nil
}

// program puts a shell script on the path under a name.
func program(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// onlyThese is a path with nothing but the programs put there and the system's own.
func onlyThese(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return dir
}

func TestGitProgramIsTheUsersOrTheFirstThatIsInstalled(t *testing.T) {
	bin, cwd := onlyThese(t), t.TempDir()
	cwd, _ = filepath.EvalSymlinks(cwd)
	seen := filepath.Join(bin, "seen")
	w := &worker.Worker{Name: "x", Cwd: cwd}
	open := func(git string) (string, tea.Msg) {
		_ = os.Remove(seen)
		msg := perform(t, openGit(config.Tools{Git: git}, w))
		ran, _ := os.ReadFile(seen)
		return strings.TrimSpace(string(ran)), msg
	}
	if _, err := exec.LookPath("tig"); err != nil { // Linux may have it in /usr/bin.
		_, msg := open("auto")
		rig.Matches(t, string(msg.(noteMsg)), "Install lazygit or tig")
		program(t, bin, "tig", `echo "tig $* $PWD" > `+seen)
		ran, _ := open("auto")
		rig.Equal(t, ran, "tig  "+cwd)
	}
	program(t, bin, "tig", `echo "tig $* $PWD" > `+seen)
	program(t, bin, "lazygit", `echo "lazygit $* $PWD" > `+seen)
	ran, msg := open("auto")
	rig.Equal(t, ran, "lazygit  "+cwd)
	rig.Equal(t, msg, tea.Msg(noteMsg("")))
	ran, _ = open("tig status")
	rig.Equal(t, ran, "tig status "+cwd)
	_, msg = open("nothing-here --x")
	rig.Equal(t, msg, tea.Msg(noteMsg("nothing-here isn't installed.")))
	w.Cwd = "/nowhere"
	_, msg = open("tig")
	rig.Equal(t, msg, tea.Msg(noteMsg("Its folder is gone.")))
}

func TestCopyUsesPbcopyButNotOverSSH(t *testing.T) {
	bin := onlyThese(t)
	program(t, bin, "pbcopy", "cat > "+bin+"/copied")
	t.Setenv("SSH_CONNECTION", "")
	rig.Matches(t, string(perform(t, copyCmd("a\nb")).(noteMsg)), "^Copied")
	copied, _ := os.ReadFile(bin + "/copied")
	rig.Equal(t, string(copied), "a\nb")
	rig.Matches(t, string(perform(t, copyCmd(" ")).(noteMsg)), "nothing to copy")
	_ = os.Remove(bin + "/copied")
	t.Setenv("SSH_CONNECTION", "here")
	both := copyCmd("a")().(tea.BatchMsg)
	rig.Equal(t, both[1](), tea.Msg(noteMsg("Asked the terminal to copy its last message.")))
	rig.Equal(t, disk.IsFile(bin+"/copied"), false)
}

func TestEveryLineOfATranscriptCanBeSearched(t *testing.T) {
	turn := &transcript.Transcript{}
	turn.Tell("Brief", "# Fix it\n\n- the `port`")
	claudeEvents(turn, rig.Text("Looking **here**."), rig.Bash("1", "ls\npwd"), rig.Answered("1", "one\ttwo\n\x1b[31mthree"),
		rig.Use("2", "Edit", rig.Object{"file_path": "/w/app/a.go", "old_string": "old", "new_string": "new"}), rig.Text("Done."))
	w := &worker.Worker{Name: "x", Cwd: "/w/app", Dir: filepath.Join(worker.Root(), "x")}
	var lines []string
	eachLine(turn, w, func(h hit) { lines = append(lines, h.line("")) })
	rig.Same(t, lines,
		"x:0:-1\tFix it\n", "x:0:-1\t• the port\n",
		"x:1:-1\tLooking here.\n",
		"x:1:0\tls\n", "x:1:0\tpwd\n", "x:1:0\tone  two\n", "x:1:0\tthree\n",
		"x:1:1\tEdit a.go\n", "x:1:1\told\n", "x:1:1\tnew\n", "x:1:1\t(still running)\n",
		"x:2:-1\tDone.\n")
	for _, name := range []string{"", "x"} {
		h, ok := parseHit(hit{dir: ".history/x.12", item: 3, call: -1, text: "a: b"}.line(name))
		rig.Equal(t, ok, true)
		rig.Equal(t, h, hit{dir: ".history/x.12", item: 3, call: -1, text: "a: b"})
	}
	for _, wrong := range []string{"", "text", "x:y:z\ttext", "x:-1:0\ttext"} {
		_, ok := parseHit(wrong)
		rig.Equal(t, ok, false)
	}
}

func TestSearchOpensAndMarksTheLine(t *testing.T) {
	turn := many(40)
	for n := range 40 {
		claudeEvents(turn, rig.Answered(fmt.Sprint(n), fmt.Sprintf("out %d a\nlong %s\nout %d b", n, strings.Repeat("word ", 40), n)))
	}
	claudeEvents(turn, rig.Text("Two."), rig.Bash("a", "x"), rig.Answered("a", "first"), rig.Bash("b", "y"), rig.Answered("b", "second"), rig.Text("The end."))
	s := screenOf(turn, 20)
	s.lines()
	marked := func() (found []string) {
		for _, line := range s.lines() {
			if strings.HasPrefix(line, "▌") {
				found = append(found, line)
			}
		}
		return found
	}
	s.show(hit{item: 5, call: -1, text: "out 5 b"})
	rig.Same(t, marked(), "▌   │ out 5 b")
	rig.Equal(t, turn.Items[5].Open && !turn.Items[4].Open, true)
	// One that's wrapped is found by how it starts.
	s.show(hit{item: 7, call: -1, text: "long " + strings.TrimSpace(strings.Repeat("word ", 40))})
	rig.Equal(t, len(marked()), 1)
	rig.Matches(t, marked()[0], "│ long word")
	s.show(hit{item: 40, call: 1, text: "second"})
	rig.Same(t, marked(), "▌     │ second")
	rig.Equal(t, turn.Items[40].Open && turn.Items[40].Calls[1].Open && !turn.Items[40].Calls[0].Open, true)
	s.show(hit{item: 41, call: -1, text: "The end."})
	rig.Same(t, marked(), "▌ The end.")
	s.show(hit{item: 99, text: "x"}) // It has nothing like that.
}

func TestSearchProgramPicksTheLine(t *testing.T) {
	bin := onlyThese(t)
	turn := turnOf(rig.Text("Hello."), rig.Bash("1", "ls"), rig.Answered("1", "needle"))
	w := &worker.Worker{Name: "x", Cwd: "/", Dir: filepath.Join(worker.Root(), "x")}
	program(t, bin, "finder", `grep "$1"`)
	search := func(command string) tea.Msg { return perform(t, search(config.Tools{Search: command}, w, turn)) }
	rig.Equal(t, search("finder needle"), tea.Msg(pickedMsg{hit: hit{dir: "x", item: 0, call: 0, text: "needle"}}))
	rig.Equal(t, search("finder nothing"), tea.Msg(noteMsg("")))
	rig.Equal(t, search("exit 130"), tea.Msg(noteMsg("")))
	rig.Equal(t, search("exit 2"), tea.Msg(noteMsg("exit status 2")))
	rig.Equal(t, search("fzf-not-here"), tea.Msg(noteMsg("fzf-not-here isn't installed.")))
}

// fzf's own options are only right if fzf says so.
func TestDefaultSearchWorksWithFzf(t *testing.T) {
	if _, err := exec.LookPath("fzf"); err != nil {
		t.Skip("fzf isn't installed")
	}
	t.Setenv("FZF_DEFAULT_OPTS", "--multi --height 40% --preview 'cat {}'")
	turn := turnOf(rig.Text("Hello."), rig.Bash("1", "ls"), rig.Answered("1", "a needle\nx:1"))
	w := &worker.Worker{Name: "x", Cwd: "/", Dir: filepath.Join(worker.Root(), "x")}
	command := config.Default().Tools.Search
	rig.Equal(t, perform(t, search(config.Tools{Search: command + " --filter needle"}, w, turn)), tea.Msg(pickedMsg{hit: hit{dir: "x", item: 0, call: 0, text: "a needle"}}))
	// The ids aren't searched, and letters apart don't match.
	rig.Equal(t, perform(t, search(config.Tools{Search: command + " --filter x:0"}, w, turn)), tea.Msg(noteMsg("")))
	rig.Equal(t, perform(t, search(config.Tools{Search: command + " --filter ndl"}, w, turn)), tea.Msg(noteMsg("")))
}

func TestSearchOfAllWorkersOpensTheOneWithTheLine(t *testing.T) {
	bin := onlyThese(t)
	b := browserOf(t)
	program(t, bin, "finder", `tee `+bin+`/lines | grep 'apps.*Check'`)
	b.config.Tools.Search = "finder"
	_, cmd := b.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	msg := perform(t, cmd)
	lines, _ := os.ReadFile(bin + "/lines")
	rig.Matches(t, string(lines), `(?m)^\.history/docs\.1:0:-1\tdocs\tb$`)
	b.Update(msg)
	rig.Equal(t, b.chosen.worker.Name, "apps")
	rig.Equal(t, *b.found, hit{dir: "apps", item: 0, call: -1, text: "Check the apps"})
}

func TestBriefIsAtTheTopAndOpens(t *testing.T) {
	turn := &transcript.Transcript{}
	turn.Tell("Brief", "one\ntwo\nthree\nfour\nfive")
	claudeEvents(turn, rig.Text("Fine."))
	turn.NextTurn(2, "again")
	rig.Equal(t, turn.LastMessage(), "Fine.")
	s := screenOf(turn, 30)
	rig.Same(t, s.lines()[2:13], "  ▶ Brief", "    one", "    two", "    three", "    … 2 more lines", "", "", "  Fine.", "", "", "    Turn 2")
	s.click(4)
	rig.Same(t, s.lines()[2:8], "› ▼ Brief", "    one", "    two", "    three", "    four", "    five")
}

func key(text string) tea.KeyPressMsg {
	switch text {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "alt+enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	if rest, found := strings.CutPrefix(text, "ctrl+"); found {
		return tea.KeyPressMsg{Code: rune(rest[0]), Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Text: text, Code: []rune(text)[0]}
}

func TestReplyStartsTheNextTurn(t *testing.T) {
	r := rig.Here(t)
	r.OK("part one.\n\nQUESTION: Which port?", "start", "parser")
	r.Run("", "wait", "parser")
	w, err := worker.Load("parser")
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(transcript.NewFollower(w, 1, 1), header(w, 1), config.Default())
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(pollMsg{})
	screen := func() string { return ansi.Strip(strings.Join(m.screen.draw(0), "\n")) }
	rig.Matches(t, screen(), `needs an answer.*r reply`)
	press := func(keys ...string) (cmd tea.Cmd) {
		for _, each := range keys {
			_, cmd = m.Update(key(each))
		}
		return cmd
	}
	press("r", "8", "q", "backspace", "0", "x", "ctrl+w", "8", "alt+enter")
	m.Update(tea.PasteMsg{Content: "q\r\nr"})
	rig.Matches(t, screen(), `(?s)  Reply: 8 *\n         q *\n         r▏.*Enter send`)
	// It's still there after a look elsewhere, where the keys are as always.
	press("esc", "?")
	rig.Equal(t, m.screen.help && !m.screen.replying, true)
	press("r", "ctrl+u", "enter")
	rig.Equal(t, m.screen.replying, true) // Nothing isn't sent.

	bin := filepath.Join(r.Root, "bin")
	program(t, bin, "edit", `echo "8080 it is" > "$1"`)
	t.Setenv("VISUAL", "edit")
	m.Update(perform(t, press("ctrl+e")))
	rig.Equal(t, m.screen.draft, "8080 it is")
	press("enter")
	rig.Equal(t, m.screen.replying, false)
	rig.Matches(t, screen(), `(?s)turn 2.*Turn 2.*8080 it is.*running`)
	rig.Until(t, "the answer", func() bool { m.Update(pollMsg{}); return m.follower.Ended })
	rig.Matches(t, screen(), `✓ finished`)
	rig.Equal(t, r.OK("", "report", "parser"), "did 8080 it is\n")
	rig.Equal(t, m.report(), "did 8080 it is")

	// Someone else's answer comes first.
	press("r", "x")
	r.OK("another", "resume", "parser")
	press("enter")
	rig.Matches(t, screen(), "was sent a message since")
	press("esc", "r")
	rig.Equal(t, m.screen.replying, false)
	r.OK("", "wait", "parser")
	r.OK("", "rm", "parser")
	m.Update(goneMsg{})
	press("r")
	rig.Matches(t, screen(), "It was deleted")
}

func TestListSaysWhatWorkersDo(t *testing.T) {
	b := browserOf(t)
	apps := b.entries[slices.IndexFunc(b.entries, func(e *entry) bool { return e.worker.Name == "apps" })].worker
	log, _ := os.OpenFile(apps.Files(1).Log, os.O_APPEND|os.O_WRONLY, 0o600)
	defer log.Close()
	emit := func(old time.Duration, events ...any) {
		at := time.Now().Add(-old).UnixMilli()
		reader := &agent.ClaudeReader{Emit: func(u acp.Update) {
			fmt.Fprintln(log, string(acp.Raw(acp.Notification{JSONRPC: "2.0", Method: "session/update", Params: acp.UpdateParams{Update: acp.Raw(u), Meta: &acp.LogMeta{At: at}}})))
		}}
		for _, event := range events {
			reader.Read(acp.Raw(event))
		}
		b.Update(refreshMsg{})
	}
	emit(5*time.Minute, rig.Text("Having a look."))
	rig.Matches(t, shownBy(b), `Having a look\. · quiet for 5m`)
	emit(3*time.Minute, rig.Use("1", "Bash", rig.Object{"description": strings.Repeat("Run the tests ", 9)}))
	rig.Matches(t, shownBy(b), `Bash: Run the tests.*… · for 3m\n`)
	for _, line := range b.draw() {
		rig.Equal(t, ansi.StringWidth(line) <= b.columns, true)
	}
	b.press("c", "h", "e", "c", "k") // Its brief is still found.
	rig.Matches(t, shownBy(b), `1 of 5`)
	b.press("esc")
	_ = disk.WriteJSON(apps.Files(1).Result, worker.Result{OK: true, State: "finished", Report: "All good."})
	b.Update(refreshMsg{})
	rig.Matches(t, shownBy(b), `All good\.`)
	rig.Equal(t, len(b.watches), 0)
}

func TestListCountsTokens(t *testing.T) {
	b := browserOf(t)
	rig.Equal(t, strings.Contains(shownBy(b), "Today"), false)
	w := &worker.Worker{Name: "costly", Agent: "claude", Turn: 2, Cwd: "/w", Dir: filepath.Join(worker.Root(), "costly")}
	_ = os.MkdirAll(w.Dir, 0o700)
	_ = w.Save()
	for n, input := range []int64{4_000_000, 5_000_000} {
		_ = disk.WriteJSON(w.Files(n+1).Result, worker.Result{OK: true, State: "finished", Usage: &acp.Usage{Input: input, Cached: input / 2, Output: 50_000}})
	}
	long := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(w.Files(1).Result, long, long)
	b.Update(refreshMsg{})
	b.columns = 130
	rig.Matches(t, shownBy(b), `(?s)^    Worker .*Tokens +Took.*costly .* 9\.1M +.*Type to filter +Today: 5050k tokens, 50% cached   Enter open`)
	b.columns = 45
	rig.Equal(t, strings.Contains(shownBy(b), "Tokens"), false)
	rig.Equal(t, strings.Contains(shownBy(b), "Today"), false)
	for want, n := range map[string]int64{"950": 950, "120k": 119_600, "1.0M": 999_600, "9.9M": 9_940_000, "10M": 9_960_000, "214M": 214_000_000} {
		rig.Equal(t, count(n), want)
	}
}

func TestListStopsAndDeletesOnceConfirmed(t *testing.T) {
	r := rig.Here(t)
	b := newBrowser(config.Default())
	b.config.History = "30d"
	press := func(keys ...string) (cmd tea.Cmd) {
		for _, each := range keys {
			_, cmd = b.Update(key(each))
		}
		return cmd
	}
	refresh := func() string { b.Update(refreshMsg{}); return shownBy(b) }
	repo := r.Repo("app")
	r.OK("busy", "start", "parser", "--worktree", "--cwd", repo)
	// Before its agent runs, it can't note that it was stopped. Before it says something, the
	// next turn sends this brief again.
	rig.Until(t, "the agent", func() bool {
		log, _ := os.ReadFile(filepath.Join(r.Dir, "log-1.jsonl"))
		return strings.Contains(string(log), "go test")
	})
	refresh()
	press("ctrl+x")
	rig.Matches(t, shownBy(b), `Stop parser\?.*y yes`)
	press("n")
	rig.Matches(t, shownBy(b), `Type to filter`)
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	rig.Matches(t, shownBy(b), `(?s)parser +stopped.*Stopped parser\.`)

	// A yes is only to what was asked: it was resumed since.
	press("ctrl+x")
	rig.Matches(t, shownBy(b), `Delete parser and its worktree\? Its transcript stays for 30d\.`)
	r.OK("hold", "resume", "parser")
	rig.Until(t, "the agent", func() bool { return disk.IsFile(filepath.Join(r.Dir, "agent-2")) })
	rig.Matches(t, string(perform(t, press("y")).(noteMsg)), "parser is still running")
	r.OK("", "stop", "parser")

	// Work that's nowhere else stays.
	tree := filepath.Join(repo, ".worktree/parser")
	_ = os.WriteFile(filepath.Join(tree, "new"), nil, 0o600)
	refresh()
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	rig.Matches(t, shownBy(b), `parser has uncommitted changes`)
	rig.Equal(t, disk.IsFile(filepath.Join(tree, "new")), true)
	_ = os.Remove(filepath.Join(tree, "new"))
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	rig.Matches(t, shownBy(b), `(?s)parser +stopped.*Deleted parser\.`)
	_, err := os.Stat(tree)
	rig.Equal(t, os.IsNotExist(err), true)

	press("ctrl+r")
	rig.Equal(t, b.reply && b.chosen.deleted, true)
	press("ctrl+x")
	rig.Matches(t, shownBy(b), `Delete parser's transcript for good\?`)
	b.Update(perform(t, press("y")))
	rig.Matches(t, shownBy(b), `No workers`)
	rig.Equal(t, len(r.History()), 0)
}

func TestListHasHelp(t *testing.T) {
	b := browserOf(t)
	b.press("?")
	rig.Matches(t, shownBy(b), `(?s)Worker.*Ctrl\+F +search all.*Ctrl\+X.*\? close help`)
	for _, b.rows = range []int{30, 10, 4} {
		rig.Equal(t, len(b.draw()) <= b.rows, true)
	}
	rig.Equal(t, b.press("esc"), false)
	rig.Equal(t, strings.Contains(shownBy(b), "Ctrl+F"), false)
	b.press("a", "?") // It's a letter now.
	rig.Equal(t, b.filter, "a?")
}

func TestViewOfATurnThatWasReadBeforeSaysHowItEnded(t *testing.T) {
	b := browserOf(t)
	w := b.entries[slices.IndexFunc(b.entries, func(e *entry) bool { return e.worker.Name == "docs" })].worker
	m := newModel(transcript.NewFollower(w, 1, 1), "title", b.config)
	_, _ = m.follower.Poll() // As the list does to show what was searched for.
	m.View()
	m.Update(pollMsg{})
	rig.Matches(t, ansi.Strip(m.View().Content), `✓ .*1m 30s`)
}
