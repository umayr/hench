package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func (r *rig) history() []string {
	found, _ := filepath.Glob(filepath.Join(r.root, "state/hench/.history/*"))
	return found
}

func TestDeletedWorkersGoToTheHistoryWhenItIsOn(t *testing.T) {
	r := newRig(t)
	for range 2 {
		r.ok("one", "start", "parser")
		r.ok("", "wait", "parser")
		r.ok("", "rm", "parser")
	}
	equal(t, len(r.history()), 0)

	r.config("history = '30d'\n")
	for range 2 { // The second doesn't replace the first.
		r.ok("one", "start", "parser")
		r.ok("", "wait", "parser")
		r.ok("", "rm", "parser")
	}
	kept := r.history()
	equal(t, len(kept), 2)
	files, _ := os.ReadDir(kept[0])
	var names []string
	for _, file := range files {
		names = append(names, file.Name())
	}
	same(t, names, "brief-1.md", "log-1.jsonl", "result-1.json", "worker.json")
	equal(t, r.ok("", "list"), "") // It's no worker any more.
	matches(t, r.run("", "report", "parser").err, "no worker")

	// What's too old goes with the next start or rm.
	old := filepath.Join(filepath.Dir(kept[0]), fmt.Sprintf("parser.%d", time.Now().Add(-31*24*time.Hour).UnixMilli()))
	if err := os.Rename(kept[0], old); err != nil {
		t.Fatal(err)
	}
	r.ok("one", "start", "parser")
	same(t, r.history(), kept[1])
	r.ok("", "wait", "parser")

	// Settings that are wrong lose nothing.
	r.config("history = 'x'\n")
	got := r.run("", "rm", "parser")
	equal(t, got.code, exitFailed)
	matches(t, got.err, "not a duration")
	matches(t, r.ok("", "list"), "^parser")
}

func TestOldWorkersGoToTheHistoryToo(t *testing.T) {
	r := newRig(t)
	r.config("history = '30d'\nkeep_logs = '0s'\n")
	r.ok("one", "start", "old")
	r.ok("", "wait", "old")
	r.ok("one", "start", "parser")
	equal(t, len(r.history()), 1)
}

// browserOf is a browser on a state folder of its own.
func browserOf(t *testing.T) *browser {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home, _ := os.UserHomeDir()
	add := func(dir, name string, r *worker.Result, brief string, old time.Duration) {
		w := &worker.Worker{Name: name, Agent: "claude", Model: "sonnet", Cwd: "/w/" + name, Turn: 1, Dir: dir}
		if filepath.Base(dir) == "docs" {
			w.Cwd = home + "/app/.worktree/docs"
		}
		_ = os.MkdirAll(dir, 0o700)
		_ = w.Save()
		_ = os.WriteFile(w.Files(1).Brief, []byte(brief), 0o600)
		_ = os.WriteFile(w.Files(1).Log, nil, 0o600)
		if r == nil {
			_ = proc.Record(w.Files(1).Run, os.Getpid())
			return
		}
		_ = disk.WriteJSON(w.Files(1).Result, r)
		when := time.Now().Add(-old)
		_ = os.Chtimes(w.Files(1).Result, when, when)
	}
	live := func(name string) string { return filepath.Join(worker.Root(), name) }
	add(live("apps"), "apps", nil, "# Check the **apps**\n\nMore.", 0)
	add(live("docs"), "docs", &worker.Result{OK: true, State: "finished", Report: "\n## Docs are `done`\nx", DurationMS: 90_000}, "b", 3*time.Hour)
	add(live("broken"), "broken", &worker.Result{State: "failed", Reason: "no\x1b[31m model"}, "b", time.Hour)
	add(live("asks"), "asks", &worker.Result{State: "asking", Question: "Which port?"}, "b", 5*time.Hour)
	add(filepath.Join(worker.HistoryRoot(), "docs.1"), "docs", &worker.Result{OK: true, State: "finished", Report: "An older one."}, "b", 72*time.Hour)
	b := newBrowser(config.Default())
	b.rows = 40
	if err := b.load(); err != nil {
		t.Fatal(err)
	}
	return b
}

func shownBy(b *browser) string {
	var lines []string
	for _, line := range b.draw() {
		lines = append(lines, strings.TrimRight(ansi.Strip(line), " ▄▀"))
	}
	return strings.Join(lines, "\n")
}

func (b *browser) press(keys ...string) (quit bool) {
	codes := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "down": tea.KeyDown, "up": tea.KeyUp, "end": tea.KeyEnd, "backspace": tea.KeyBackspace}
	for _, key := range keys {
		msg := tea.KeyPressMsg{Text: key}
		if code, found := codes[key]; found {
			msg = tea.KeyPressMsg{Code: code}
		}
		_, cmd := b.Update(msg)
		quit = cmd != nil
	}
	return quit
}

func TestBrowserIsATable(t *testing.T) {
	b := browserOf(t)
	matches(t, shownBy(b), `(?s)^  hench\n\n    Worker   Status         Model    Folder +Took     Ended\n  ─{76}\n\n`+
		`› \? asks     needs answer   sonnet   /w/asks +5h ago\n    Which port\?\n\n`+
		`  ⠋ apps     running        sonnet   /w/apps +<1m         –\n    Check the apps\n\n`+
		`  ✗ broken   failed         sonnet   /w/broken +1h ago\n    no model\n\n`+
		`  ✓ docs     finished       sonnet   ~/app +1m    3h ago\n    Docs are done\n\n`+
		`  ✓ docs     deleted        sonnet   /w/docs +3d ago\n    An older one\.\n`)
	// A wide pane has the summary between the others.
	b.columns = 120
	matches(t, shownBy(b), `(?s)    Worker   Status         Model    Folder      Summary +Took     Ended\n  ─{116}\n\n`+
		`› \? asks     needs answer   sonnet   /w/asks     Which port\? +5h ago\n\n`+
		`  ⠋ apps     running        sonnet   /w/apps     Check the apps +<1m         –\n\n`+
		`  ✗ broken   failed         sonnet   /w/broken   no model +1h ago\n\n`+
		`  ✓ docs     finished       sonnet   ~/app       Docs are done +1m    3h ago\n\n`+
		`  ✓ docs     deleted        sonnet   /w/docs     An older one\. +3d ago\n`)
	for _, line := range b.draw() {
		if text := strings.TrimRight(ansi.Strip(line), " "); strings.HasSuffix(text, "ago") || strings.HasSuffix(text, "Ended") {
			equal(t, ansi.StringWidth(text), 118)
		}
	}
	for _, columns := range []int{120, 80, 45, 20} {
		for _, b.rows = range []int{30, 10, 4} {
			b.columns = columns
			drawn := b.draw()
			equal(t, len(drawn) <= b.rows, true)
			for _, line := range drawn {
				equal(t, ansi.StringWidth(line) <= columns, true)
			}
		}
	}
}

func TestBrowserPadsTheSelectedWorker(t *testing.T) {
	b := browserOf(t)
	// Half a row above and below, in the colour that the worker's own rows have behind them.
	colour := strings.TrimPrefix(testLooks[transcript.Asking].back, "48;2;")
	card := func() (kinds string) {
		for _, line := range b.draw() {
			kind := " "
			if strings.Contains(line, "38;2;"+colour+"m▄") {
				kind = "▄"
			} else if strings.Contains(line, "38;2;"+colour+"m▀") {
				kind = "▀"
			} else if strings.Contains(line, "48;2;"+colour+"m") {
				kind = "█"
			}
			if kind != " " {
				equal(t, ansi.StringWidth(line), b.columns-1) // A column in from both sides.
			}
			kinds += kind
		}
		return strings.TrimRight(kinds, " ")
	}
	equal(t, card(), "    ▄██▀")
	b.columns = 120
	equal(t, card(), "    ▄█▀")
	b.rows = 10
	equal(t, card(), " █")
}

func TestBrowserOnlyTurnsTheLoadersOfRunningWorkers(t *testing.T) {
	b := browserOf(t)
	_, next := b.Update(refreshMsg{})
	equal(t, next != nil && b.spinning, true)
	before := b.View()
	b.Update(spinMsg{})
	equal(t, b.View().Content == before.Content, true) // Nothing else is drawn again.
	equal(t, len(b.loaders), 1)
	at := b.loaders[0]
	matches(t, strings.Split(ansi.Strip(before.Content), "\n")[at.y], `^  ⠋ apps`)
	equal(t, listLoaders{browser: b}.String(), testLooks.turn([]loader{{x: 2, y: at.y, state: transcript.Plain}}, 1))
	b.press("a", "n", "s", "w", "e", "r")
	b.View()
	equal(t, len(b.loaders), 0)
	// They stop with the last running worker, and start with the next.
	all := b.entries
	b.entries = all[:1]
	_, next = b.Update(spinMsg{})
	equal(t, next == nil && !b.spinning, true)
	b.Update(refreshMsg{})
	equal(t, b.spinning, true)
}

func TestBrowserFiltersAsYouType(t *testing.T) {
	b := browserOf(t)
	b.press("d", "o", "c", "s", " ", "o", "l", "d", "e", "r")
	matches(t, shownBy(b), `(?s)─\n\n› ✓ docs     deleted.*Filter: docs older▏ 1 of 5`)
	equal(t, b.press("q"), false) // It's a letter now.
	matches(t, shownBy(b), "(?s)None match.* 0 of 5")
	equal(t, b.press("enter"), false)
	b.press("backspace")
	matches(t, shownBy(b), "1 of 5")
	equal(t, b.press("esc"), false)
	matches(t, shownBy(b), "Type to filter .*q quit")
	equal(t, b.press("q"), true)
	equal(t, b.chosen == nil, true)
}

func TestBrowserOpensWhatIsSelectedOrClicked(t *testing.T) {
	b := browserOf(t)
	equal(t, b.press("down", "enter"), true)
	equal(t, b.chosen.worker.Name, "apps")
	b.press("end")
	b.press("enter")
	equal(t, b.chosen.deleted, true)
	click := func(y int) bool {
		b.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
		_, cmd := b.Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
		return cmd != nil
	}
	equal(t, click(2), false) // The columns' names.
	equal(t, click(5), true)
	equal(t, b.chosen.worker.Name, "asks")
}

func TestBrowserKeepsItsPlaceAsWorkersComeAndGo(t *testing.T) {
	b := browserOf(t)
	b.press("down", "down")
	matches(t, shownBy(b), `› ✗ broken`)
	c := &config.Config{History: "30d"}
	if err := b.entries[0].worker.Remove(c); err != nil {
		t.Fatal(err)
	}
	_, next := b.Update(refreshMsg{})
	equal(t, next != nil, true)
	matches(t, shownBy(b), `(?s)─\n\n  ⠋ apps.*› ✗ broken.*\? asks +deleted`)
	// A short pane scrolls to what's selected.
	b.rows = 8
	b.press("end")
	matches(t, shownBy(b), `› `)
	b.press("up", "up", "up", "up", "up")
	matches(t, shownBy(b), `(?s)Worker .*Ended\n› ⠋ apps`)
}

func TestEscGoesBackToTheListOnlyWhenOpenedFromIt(t *testing.T) {
	w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title")}
	esc := func() bool {
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		return cmd != nil
	}
	equal(t, esc(), false)
	m.screen.back = true
	matches(t, ansi.Strip(strings.Join(m.screen.draw(0), "\n")), `Esc back · \? help`)
	m.screen.key("?")
	matches(t, ansi.Strip(strings.Join(m.screen.draw(0), "\n")), `q, Esc +back to the list`)
	equal(t, esc(), false) // It closes the help first.
	equal(t, esc(), true)
}

func TestBrowserOnlyPaintsWhatIsOnTheScreen(t *testing.T) {
	b := browserOf(t)
	painting := func() float64 { return testing.AllocsPerRun(20, func() { b.draw() }) }
	few := painting()
	for range 2000 {
		b.entries = append(b.entries, b.entries[len(b.entries)-1])
	}
	equal(t, painting() < few*3, true)
}

func TestBrowserNeedsATerminal(t *testing.T) {
	r := newRig(t)
	matches(t, r.run("", "browse").err, "needs a terminal")
}
