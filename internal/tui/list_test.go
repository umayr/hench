package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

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
	rig.Matches(t, shownBy(b), `(?s)^  hench\n\n    Worker   Status         Model    Folder +Took     Ended\n  ─{76}\n\n`+
		`› \? asks     needs answer   sonnet   asks +5h ago\n    Which port\?\n\n`+
		`  ⠋ apps     running        sonnet   apps +<1m         –\n    Check the apps\n\n`+
		`  ✗ broken   failed         sonnet   broken +1h ago\n    no model\n\n`+
		`  ✓ docs     finished       sonnet   app +1m    3h ago\n    Docs are done\n\n`+
		`  ✓ docs     finished       sonnet   docs +3d ago\n    An older one\.\n`)
	// A wide pane has the summary after the others.
	b.columns = 120
	rig.Matches(t, shownBy(b), `(?s)    Worker   Status         Model    Folder   Took     Ended   Summary\n  ─{116}\n\n`+
		`› \? asks     needs answer   sonnet   asks +5h ago   Which port\?\n\n`+
		`  ⠋ apps     running        sonnet   apps +<1m         –   Check the apps\n\n`+
		`  ✗ broken   failed         sonnet   broken +1h ago   no model\n\n`+
		`  ✓ docs     finished       sonnet   app +1m    3h ago   Docs are done\n\n`+
		`  ✓ docs     finished       sonnet   docs +3d ago   An older one\.\n`)
	b.columns = 80
	for _, line := range b.draw() {
		if text := strings.TrimRight(ansi.Strip(line), " "); strings.HasSuffix(text, "ago") || strings.HasSuffix(text, "Ended") {
			rig.Equal(t, ansi.StringWidth(text), 78)
		}
	}
	for _, columns := range []int{120, 80, 45, 20} {
		for _, b.rows = range []int{30, 10, 4} {
			b.columns = columns
			drawn := b.draw()
			rig.Equal(t, len(drawn) <= b.rows, true)
			for _, line := range drawn {
				rig.Equal(t, ansi.StringWidth(line) <= columns, true)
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
				rig.Equal(t, ansi.StringWidth(line), b.columns-1) // A column in from both sides.
			}
			kinds += kind
		}
		return strings.TrimRight(kinds, " ")
	}
	rig.Equal(t, card(), "    ▄██▀")
	b.columns = 120
	rig.Equal(t, card(), "    ▄█▀")
	b.rows = 10
	rig.Equal(t, card(), " █")
}

func TestBrowserOnlyTurnsTheLoadersOfRunningWorkers(t *testing.T) {
	b := browserOf(t)
	_, next := b.Update(refreshMsg{})
	rig.Equal(t, next != nil && b.spinning, true)
	before := b.View()
	b.Update(spinMsg{})
	rig.Equal(t, b.View().Content == before.Content, true) // Nothing else is drawn again.
	rig.Equal(t, len(b.loaders), 1)
	at := b.loaders[0]
	rig.Matches(t, strings.Split(ansi.Strip(before.Content), "\n")[at.y], `^  ⠋ apps`)
	rig.Equal(t, listLoaders{browser: b}.String(), testLooks.turn([]loader{{x: 2, y: at.y, state: transcript.Plain}}, 1))
	b.press("a", "n", "s", "w", "e", "r")
	b.View()
	rig.Equal(t, len(b.loaders), 0)
	// They stop with the last running worker, and start with the next.
	all := b.entries
	b.entries = all[:1]
	_, next = b.Update(spinMsg{})
	rig.Equal(t, next == nil && !b.spinning, true)
	b.Update(refreshMsg{})
	rig.Equal(t, b.spinning, true)
}

func TestBrowserFiltersAsYouType(t *testing.T) {
	b := browserOf(t)
	b.press("d", "o", "c", "s", " ", "o", "l", "d", "e", "r")
	rig.Matches(t, shownBy(b), `(?s)─\n\n› ✓ docs     finished.*Filter: docs older▏ 1 of 5`)
	rig.Equal(t, b.press("q"), false) // It's a letter now.
	rig.Matches(t, shownBy(b), "(?s)None match.* 0 of 5")
	rig.Equal(t, b.press("enter"), false)
	b.press("backspace")
	rig.Matches(t, shownBy(b), "1 of 5")
	rig.Equal(t, b.press("esc"), false)
	rig.Matches(t, shownBy(b), "Type to filter .*q quit")
	rig.Equal(t, b.press("q"), true)
	rig.Equal(t, b.chosen == nil, true)
}

func TestBrowserFindsDeletedWorkers(t *testing.T) {
	b := browserOf(t)
	b.press("d", "e", "l", "e", "t", "e", "d")
	rig.Equal(t, len(b.shown()), 1)
	// All of their row is dim, until it's selected.
	b.press("esc")
	drawn := strings.Join(b.draw(), "\n")
	rig.Equal(t, strings.Count(drawn, bold("docs")), 1)
	rig.Equal(t, strings.Count(drawn, dim("docs")), 2) // One is the folder.
	b.press("end")
	rig.Equal(t, strings.Count(strings.Join(b.draw(), "\n"), bold("docs")), 2)
}

func TestBrowserUsesTheWidthForTheSummary(t *testing.T) {
	b := browserOf(t)
	b.entries[1].about = firstLine(strings.Repeat("word ", 50) + "end")
	b.columns = 340
	rig.Matches(t, shownBy(b), `word end\n`)
}

func TestBrowserOpensWhatIsSelectedOrClicked(t *testing.T) {
	b := browserOf(t)
	rig.Equal(t, b.press("down", "enter"), true)
	rig.Equal(t, b.chosen.worker.Name, "apps")
	b.press("end")
	b.press("enter")
	rig.Equal(t, b.chosen.deleted, true)
	click := func(y int) bool {
		b.Update(tea.MouseClickMsg{Y: y, Button: tea.MouseLeft})
		_, cmd := b.Update(tea.MouseReleaseMsg{Y: y, Button: tea.MouseLeft})
		return cmd != nil
	}
	rig.Equal(t, click(2), false) // The columns' names.
	rig.Equal(t, click(5), true)
	rig.Equal(t, b.chosen.worker.Name, "asks")
}

func TestBrowserKeepsItsPlaceAsWorkersComeAndGo(t *testing.T) {
	b := browserOf(t)
	b.press("down", "down")
	rig.Matches(t, shownBy(b), `› ✗ broken`)
	c := &config.Config{History: "30d"}
	if err := b.entries[0].worker.Remove(c); err != nil {
		t.Fatal(err)
	}
	_, next := b.Update(refreshMsg{})
	rig.Equal(t, next != nil, true)
	rig.Matches(t, shownBy(b), `(?s)─\n\n  ⠋ apps.*› ✗ broken.*\? asks +asked`)
	// A short pane scrolls to what's selected.
	b.rows = 8
	b.press("end")
	rig.Matches(t, shownBy(b), `› `)
	b.press("up", "up", "up", "up", "up")
	rig.Matches(t, shownBy(b), `(?s)Worker .*Ended\n› ⠋ apps`)
}

func TestEscGoesBackToTheListOnlyWhenOpenedFromIt(t *testing.T) {
	w := &worker.Worker{Name: "x", Turn: 1, Dir: t.TempDir()}
	f := transcript.NewFollower(w, 1, 1)
	m := &model{follower: f, screen: newScreen(&f.Transcript, testLooks, "/", "title")}
	esc := func() bool {
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		return cmd != nil
	}
	rig.Equal(t, esc(), false)
	m.screen.back = true
	rig.Matches(t, ansi.Strip(strings.Join(m.screen.draw(0), "\n")), `Esc back · \? help`)
	m.screen.key("?")
	rig.Matches(t, ansi.Strip(strings.Join(m.screen.draw(0), "\n")), `q, Esc +back to the list`)
	rig.Equal(t, esc(), false) // It closes the help first.
	rig.Equal(t, esc(), true)
}

func TestBrowserOnlyPaintsWhatIsOnTheScreen(t *testing.T) {
	b := browserOf(t)
	painting := func() float64 { return testing.AllocsPerRun(20, func() { b.draw() }) }
	few := painting()
	for range 2000 {
		b.entries = append(b.entries, b.entries[len(b.entries)-1])
	}
	rig.Equal(t, painting() < few*3, true)
}

func TestEffortHasAColumn(t *testing.T) {
	browserOf(t)
	for name, on := range map[string][2]string{
		"asks": {"opus", "xhigh"}, "apps": {"haiku", "medium"}, "broken": {"sonnet", "medium"},
	} {
		w, err := worker.Load(name)
		rig.Equal(t, err, nil)
		w.Model, w.Effort = on[0], on[1]
		rig.Equal(t, w.Save(), nil)
	}
	b := newBrowser(config.Default())
	b.rows = 40
	rig.Equal(t, b.load(), nil)
	for _, columns := range []int{120, 80} {
		b.columns = columns
		drawn := shownBy(b)
		t.Logf("%d columns:\n%s", columns, drawn)
		for _, want := range []string{
			`Model +Effort +Folder`, `asks +needs answer +opus +xhigh +asks`, `apps +running +haiku +medium +apps`,
			`broken +failed +sonnet +medium +broken`, `docs +finished +sonnet +app`,
		} {
			rig.Matches(t, drawn, want)
		}
		for _, line := range b.draw() {
			rig.Equal(t, ansi.StringWidth(line) <= columns, true)
		}
	}
	b.press("m", "e", "d", "i", "u", "m")
	drawn := shownBy(b)
	rig.Matches(t, drawn, `(?s)apps.*broken`)
	rig.Equal(t, strings.Contains(drawn, "asks") || strings.Contains(drawn, "docs"), false)
}

func TestEffortIsShownInTheHeaderAndTitle(t *testing.T) {
	for _, each := range []struct {
		worker        worker.Worker
		header, title string
	}{
		{worker.Worker{Agent: "claude", Model: "sonnet"}, "parser claude · sonnet · /w", "parser · sonnet"},
		{worker.Worker{Agent: "claude", Model: "sonnet", Effort: "high"}, "parser claude · sonnet high · /w", "parser · sonnet high"},
		{worker.Worker{Agent: "pi", Model: "x/small", Effort: "low"}, "parser pi · x/small low · /w", "parser · small low"},
		{worker.Worker{Agent: "new", Effort: "h\x1b[31migh"}, "parser new high · /w", "parser · new high"},
		{worker.Worker{Agent: "new"}, "parser new · /w", "parser · new"},
	} {
		w := each.worker
		w.Name, w.Cwd = "parser", "/w"
		rig.Equal(t, strings.TrimSpace(ansi.Strip(header(&w, 1))), each.header)
		rig.Equal(t, windowTitle(&w), each.title)
	}
}
