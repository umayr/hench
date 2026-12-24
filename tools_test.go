package main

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

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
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
		matches(t, string(msg.(noteMsg)), "Install lazygit or tig")
		program(t, bin, "tig", `echo "tig $* $PWD" > `+seen)
		ran, _ := open("auto")
		equal(t, ran, "tig  "+cwd)
	}
	program(t, bin, "tig", `echo "tig $* $PWD" > `+seen)
	program(t, bin, "lazygit", `echo "lazygit $* $PWD" > `+seen)
	ran, msg := open("auto")
	equal(t, ran, "lazygit  "+cwd)
	equal(t, msg, tea.Msg(noteMsg("")))
	ran, _ = open("tig status")
	equal(t, ran, "tig status "+cwd)
	_, msg = open("nothing-here --x")
	equal(t, msg, tea.Msg(noteMsg("nothing-here isn't installed.")))
	w.Cwd = "/nowhere"
	_, msg = open("tig")
	equal(t, msg, tea.Msg(noteMsg("Its folder is gone.")))
}

func TestCopyUsesPbcopyButNotOverSSH(t *testing.T) {
	bin := onlyThese(t)
	program(t, bin, "pbcopy", "cat > "+bin+"/copied")
	t.Setenv("SSH_CONNECTION", "")
	matches(t, string(perform(t, copyCmd("a\nb")).(noteMsg)), "^Copied")
	copied, _ := os.ReadFile(bin + "/copied")
	equal(t, string(copied), "a\nb")
	matches(t, string(perform(t, copyCmd(" ")).(noteMsg)), "nothing to copy")
	_ = os.Remove(bin + "/copied")
	t.Setenv("SSH_CONNECTION", "here")
	both := copyCmd("a")().(tea.BatchMsg)
	equal(t, both[1](), tea.Msg(noteMsg("Asked the terminal to copy its last message.")))
	equal(t, disk.IsFile(bin+"/copied"), false)
}

func TestEveryLineOfATranscriptCanBeSearched(t *testing.T) {
	turn := &transcript.Transcript{}
	turn.Tell("Brief", "# Fix it\n\n- the `port`")
	claudeEvents(turn, text("Looking **here**."), bash("1", "ls\npwd"), answered("1", "one\ttwo\n\x1b[31mthree"),
		use("2", "Edit", object{"file_path": "/w/app/a.go", "old_string": "old", "new_string": "new"}), text("Done."))
	w := &worker.Worker{Name: "x", Cwd: "/w/app", Dir: filepath.Join(worker.Root(), "x")}
	var lines []string
	eachLine(turn, w, func(h hit) { lines = append(lines, h.line("")) })
	same(t, lines,
		"x:0:-1\tFix it\n", "x:0:-1\t• the port\n",
		"x:1:-1\tLooking here.\n",
		"x:1:0\tls\n", "x:1:0\tpwd\n", "x:1:0\tone  two\n", "x:1:0\tthree\n",
		"x:1:1\tEdit a.go\n", "x:1:1\told\n", "x:1:1\tnew\n", "x:1:1\t(still running)\n",
		"x:2:-1\tDone.\n")
	for _, name := range []string{"", "x"} {
		h, ok := parseHit(hit{dir: ".history/x.12", item: 3, call: -1, text: "a: b"}.line(name))
		equal(t, ok, true)
		equal(t, h, hit{dir: ".history/x.12", item: 3, call: -1, text: "a: b"})
	}
	for _, wrong := range []string{"", "text", "x:y:z\ttext", "x:-1:0\ttext"} {
		_, ok := parseHit(wrong)
		equal(t, ok, false)
	}
}

func TestSearchOpensAndMarksTheLine(t *testing.T) {
	turn := many(40)
	for n := range 40 {
		claudeEvents(turn, answered(fmt.Sprint(n), fmt.Sprintf("out %d a\nlong %s\nout %d b", n, strings.Repeat("word ", 40), n)))
	}
	claudeEvents(turn, text("Two."), bash("a", "x"), answered("a", "first"), bash("b", "y"), answered("b", "second"), text("The end."))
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
	same(t, marked(), "▌   │ out 5 b")
	equal(t, turn.Items[5].Open && !turn.Items[4].Open, true)
	// One that's wrapped is found by how it starts.
	s.show(hit{item: 7, call: -1, text: "long " + strings.TrimSpace(strings.Repeat("word ", 40))})
	equal(t, len(marked()), 1)
	matches(t, marked()[0], "│ long word")
	s.show(hit{item: 40, call: 1, text: "second"})
	same(t, marked(), "▌     │ second")
	equal(t, turn.Items[40].Open && turn.Items[40].Calls[1].Open && !turn.Items[40].Calls[0].Open, true)
	s.show(hit{item: 41, call: -1, text: "The end."})
	same(t, marked(), "▌ The end.")
	s.show(hit{item: 99, text: "x"}) // It has nothing like that.
}

func TestSearchProgramPicksTheLine(t *testing.T) {
	bin := onlyThese(t)
	turn := turnOf(text("Hello."), bash("1", "ls"), answered("1", "needle"))
	w := &worker.Worker{Name: "x", Cwd: "/", Dir: filepath.Join(worker.Root(), "x")}
	program(t, bin, "finder", `grep "$1"`)
	search := func(command string) tea.Msg { return perform(t, search(config.Tools{Search: command}, w, turn)) }
	equal(t, search("finder needle"), tea.Msg(pickedMsg{hit: hit{dir: "x", item: 0, call: 0, text: "needle"}}))
	equal(t, search("finder nothing"), tea.Msg(noteMsg("")))
	equal(t, search("exit 130"), tea.Msg(noteMsg("")))
	equal(t, search("exit 2"), tea.Msg(noteMsg("exit status 2")))
	equal(t, search("fzf-not-here"), tea.Msg(noteMsg("fzf-not-here isn't installed.")))
}

// fzf's own options are only right if fzf says so.
func TestDefaultSearchWorksWithFzf(t *testing.T) {
	if _, err := exec.LookPath("fzf"); err != nil {
		t.Skip("fzf isn't installed")
	}
	t.Setenv("FZF_DEFAULT_OPTS", "--multi --height 40% --preview 'cat {}'")
	turn := turnOf(text("Hello."), bash("1", "ls"), answered("1", "a needle\nx:1"))
	w := &worker.Worker{Name: "x", Cwd: "/", Dir: filepath.Join(worker.Root(), "x")}
	command := config.Default().Tools.Search
	equal(t, perform(t, search(config.Tools{Search: command + " --filter needle"}, w, turn)), tea.Msg(pickedMsg{hit: hit{dir: "x", item: 0, call: 0, text: "a needle"}}))
	// The ids aren't searched, and letters apart don't match.
	equal(t, perform(t, search(config.Tools{Search: command + " --filter x:0"}, w, turn)), tea.Msg(noteMsg("")))
	equal(t, perform(t, search(config.Tools{Search: command + " --filter ndl"}, w, turn)), tea.Msg(noteMsg("")))
}

func TestSearchOfAllWorkersOpensTheOneWithTheLine(t *testing.T) {
	bin := onlyThese(t)
	b := browserOf(t)
	program(t, bin, "finder", `tee `+bin+`/lines | grep 'apps.*Check'`)
	b.config.Tools.Search = "finder"
	_, cmd := b.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	msg := perform(t, cmd)
	lines, _ := os.ReadFile(bin + "/lines")
	matches(t, string(lines), `(?m)^\.history/docs\.1:0:-1\tdocs\tb$`)
	b.Update(msg)
	equal(t, b.chosen.worker.Name, "apps")
	equal(t, *b.found, hit{dir: "apps", item: 0, call: -1, text: "Check the apps"})
}

func TestBriefIsAtTheTopAndOpens(t *testing.T) {
	turn := &transcript.Transcript{}
	turn.Tell("Brief", "one\ntwo\nthree\nfour\nfive")
	claudeEvents(turn, text("Fine."))
	turn.NextTurn(2, "again")
	equal(t, turn.LastMessage(), "Fine.")
	s := screenOf(turn, 30)
	same(t, s.lines()[2:13], "  ▶ Brief", "    one", "    two", "    three", "    … 2 more lines", "", "", "  Fine.", "", "", "    Turn 2")
	s.click(4)
	same(t, s.lines()[2:8], "› ▼ Brief", "    one", "    two", "    three", "    four", "    five")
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
	r := rigHere(t)
	r.ok("part one.\n\nQUESTION: Which port?", "start", "parser")
	r.run("", "wait", "parser")
	w, err := worker.Load("parser")
	if err != nil {
		t.Fatal(err)
	}
	m := newModel(transcript.NewFollower(w, 1, 1), header(w, 1), config.Default())
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(pollMsg{})
	screen := func() string { return ansi.Strip(strings.Join(m.screen.draw(0), "\n")) }
	matches(t, screen(), `needs an answer.*r reply`)
	press := func(keys ...string) (cmd tea.Cmd) {
		for _, each := range keys {
			_, cmd = m.Update(key(each))
		}
		return cmd
	}
	press("r", "8", "q", "backspace", "0", "x", "ctrl+w", "8", "alt+enter")
	m.Update(tea.PasteMsg{Content: "q\r\nr"})
	matches(t, screen(), `(?s)  Reply: 8 *\n         q *\n         r▏.*Enter send`)
	// It's still there after a look elsewhere, where the keys are as always.
	press("esc", "?")
	equal(t, m.screen.help && !m.screen.replying, true)
	press("r", "ctrl+u", "enter")
	equal(t, m.screen.replying, true) // Nothing isn't sent.

	bin := filepath.Join(r.root, "bin")
	program(t, bin, "edit", `echo "8080 it is" > "$1"`)
	t.Setenv("VISUAL", "edit")
	m.Update(perform(t, press("ctrl+e")))
	equal(t, m.screen.draft, "8080 it is")
	press("enter")
	equal(t, m.screen.replying, false)
	matches(t, screen(), `(?s)turn 2.*Turn 2.*8080 it is.*running`)
	until(t, "the answer", func() bool { m.Update(pollMsg{}); return m.follower.Ended })
	matches(t, screen(), `✓ finished`)
	equal(t, r.ok("", "report", "parser"), "did 8080 it is\n")
	equal(t, m.report(), "did 8080 it is")

	// Someone else's answer comes first.
	press("r", "x")
	r.ok("another", "resume", "parser")
	press("enter")
	matches(t, screen(), "was sent a message since")
	press("esc", "r")
	equal(t, m.screen.replying, false)
	r.ok("", "wait", "parser")
	r.ok("", "rm", "parser")
	m.Update(goneMsg{})
	press("r")
	matches(t, screen(), "It was deleted")
}

func TestListSaysWhatWorkersDo(t *testing.T) {
	b := browserOf(t)
	apps := b.entries[slices.IndexFunc(b.entries, func(e *entry) bool { return e.worker.Name == "apps" })].worker
	log, _ := os.OpenFile(apps.Files(1).Log, os.O_APPEND|os.O_WRONLY, 0o600)
	defer log.Close()
	emit := func(old time.Duration, events ...any) {
		at := time.Now().Add(-old).UnixMilli()
		reader := &claudeReader{emit: func(u acp.Update) {
			fmt.Fprintln(log, string(acp.Raw(acp.Notification{JSONRPC: "2.0", Method: "session/update", Params: acp.UpdateParams{Update: acp.Raw(u), Meta: &acp.LogMeta{At: at}}})))
		}}
		for _, event := range events {
			reader.read(acp.Raw(event))
		}
		b.Update(refreshMsg{})
	}
	emit(5*time.Minute, text("Having a look."))
	matches(t, shownBy(b), `Having a look\. · quiet for 5m`)
	emit(3*time.Minute, use("1", "Bash", object{"description": strings.Repeat("Run the tests ", 9)}))
	matches(t, shownBy(b), `Bash: Run the tests.*… · for 3m\n`)
	for _, line := range b.draw() {
		equal(t, ansi.StringWidth(line) <= b.columns, true)
	}
	b.press("c", "h", "e", "c", "k") // Its brief is still found.
	matches(t, shownBy(b), `1 of 5`)
	b.press("esc")
	_ = disk.WriteJSON(apps.Files(1).Result, worker.Result{OK: true, State: "finished", Report: "All good."})
	b.Update(refreshMsg{})
	matches(t, shownBy(b), `All good\.`)
	equal(t, len(b.watches), 0)
}

func TestListCountsTokens(t *testing.T) {
	b := browserOf(t)
	matches(t, shownBy(b), `^  hench\n`)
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
	matches(t, shownBy(b), `(?s)^  hench +Today: 5050k tokens, 50% cached\n.*Summary +Tokens +Took.*costly .* 9\.1M +`)
	b.columns = 45
	equal(t, strings.Contains(shownBy(b), "Tokens"), false)
	for want, n := range map[string]int64{"950": 950, "120k": 119_600, "1.0M": 999_600, "9.9M": 9_940_000, "10M": 9_960_000, "214M": 214_000_000} {
		equal(t, count(n), want)
	}
}

func TestListStopsAndDeletesOnceConfirmed(t *testing.T) {
	r := rigHere(t)
	b := newBrowser(config.Default())
	b.config.History = "30d"
	press := func(keys ...string) (cmd tea.Cmd) {
		for _, each := range keys {
			_, cmd = b.Update(key(each))
		}
		return cmd
	}
	refresh := func() string { b.Update(refreshMsg{}); return shownBy(b) }
	repo := r.repo("app")
	r.ok("hold", "start", "parser", "--worktree", "--cwd", repo)
	// Before its agent runs, it can't note that it was stopped.
	until(t, "the agent", func() bool { return disk.IsFile(filepath.Join(r.dir, "agent-1")) })
	refresh()
	press("ctrl+x")
	matches(t, shownBy(b), `Stop parser\?.*y yes`)
	press("n")
	matches(t, shownBy(b), `Type to filter`)
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	matches(t, shownBy(b), `(?s)parser +stopped.*Stopped parser\.`)

	// A yes is only to what was asked: it was resumed since.
	press("ctrl+x")
	matches(t, shownBy(b), `Delete parser and its worktree\? Its transcript stays for 30d\.`)
	r.ok("hold", "resume", "parser")
	matches(t, string(perform(t, press("y")).(noteMsg)), "parser is still running")
	r.ok("", "stop", "parser")

	// Work that's nowhere else stays.
	tree := filepath.Join(repo, ".worktree/parser")
	_ = os.WriteFile(filepath.Join(tree, "new"), nil, 0o600)
	refresh()
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	matches(t, shownBy(b), `parser has uncommitted changes`)
	equal(t, disk.IsFile(filepath.Join(tree, "new")), true)
	_ = os.Remove(filepath.Join(tree, "new"))
	press("ctrl+x")
	b.Update(perform(t, press("y")))
	matches(t, shownBy(b), `(?s)parser +deleted.*Deleted parser\.`)
	_, err := os.Stat(tree)
	equal(t, os.IsNotExist(err), true)

	press("ctrl+r")
	equal(t, b.reply && b.chosen.deleted, true)
	press("ctrl+x")
	matches(t, shownBy(b), `Delete parser's transcript for good\?`)
	b.Update(perform(t, press("y")))
	matches(t, shownBy(b), `No workers`)
	equal(t, len(r.history()), 0)
}

func TestListHasHelp(t *testing.T) {
	b := browserOf(t)
	b.press("?")
	matches(t, shownBy(b), `(?s)Worker.*Ctrl\+F +search all.*Ctrl\+X.*\? close help`)
	for _, b.rows = range []int{30, 10, 4} {
		equal(t, len(b.draw()) <= b.rows, true)
	}
	equal(t, b.press("esc"), false)
	equal(t, strings.Contains(shownBy(b), "Ctrl+F"), false)
	b.press("a", "?") // It's a letter now.
	equal(t, b.filter, "a?")
}

func TestViewOfATurnThatWasReadBeforeSaysHowItEnded(t *testing.T) {
	b := browserOf(t)
	w := b.entries[slices.IndexFunc(b.entries, func(e *entry) bool { return e.worker.Name == "docs" })].worker
	m := newModel(transcript.NewFollower(w, 1, 1), "title", b.config)
	_, _ = m.follower.Poll() // As the list does to show what was searched for.
	m.View()
	m.Update(pollMsg{})
	matches(t, ansi.Strip(m.View().Content), `✓ .*1m 30s`)
}
