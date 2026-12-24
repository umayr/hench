package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// Show shows a turn in this terminal until it's over and closed, or closed earlier.
// Without a terminal it waits for the end and prints the turn.
func Show(w *worker, first, turn int, c *config.Config) error {
	f := NewFollower(w, first, turn)
	title := header(w, turn)
	l := looksOf(c.View)
	columns := 80
	if onTerminal() {
		m := newModel(f, title, c)
		if c.Pane.CloseAfter != "" {
			var err error
			if m.closeAfter, err = config.ParseDuration(c.Pane.CloseAfter); err != nil {
				return err
			}
		}
		if err := m.run(); err != nil {
			return err
		}
		title = m.screen.title // A reply started another turn.
		columns, _, _ = term.GetSize(os.Stdout.Fd())
	} else {
		for !f.ended {
			if _, err := f.poll(); err != nil {
				return err
			}
			if !f.ended {
				time.Sleep(pollEvery)
			}
		}
	}
	// Leaves the transcript, with the calls opened there, in the scrollback.
	fmt.Println(title + "\n")
	for _, r := range layout(f.transcript.items, painter{looks: l, cwd: w.Cwd, width: columns}.rows) {
		fmt.Println(l.paint(r, 0))
	}
	if f.ended {
		fmt.Println("\n" + footer(f.result))
	} else {
		fmt.Printf("\n%s is still running. Watch it again with: hench attach %[1]s\n", w.Name)
	}
	return nil
}

type (
	pollMsg struct{}
	spinMsg struct{}
	goneMsg struct{}
)

// How often a view of a turn that ended looks whether its worker was deleted.
const goneEvery = 3 * time.Second

// model is the pane as a Bubble Tea program.
type model struct {
	follower *follower
	screen   *screen
	spin     time.Duration
	frame    int
	stopping bool
	closing  bool   // Nothing is to bring the view back.
	program  string // What brings the view back.
	app      string // What the terminal is told is running.
	tools    config.Tools
	err      error
	// When the view closes by itself: this long after it was last touched. 0 is never.
	closeAfter time.Duration
	touched    time.Time // When it opened, its turn ended or someone last used it.
	gone       bool      // Whether the worker was deleted.
	// What's drawn, until something changes.
	drawn *tea.View
}

func newModel(f *follower, title string, c *config.Config) *model {
	return &model{
		follower: f, screen: newScreen(&f.transcript, looksOf(c.View), f.worker.Cwd, title),
		spin: time.Duration(c.View.SpinnerMS) * time.Millisecond, program: ownName(), app: c.App(f.worker.Agent),
		touched: now(), tools: c.Tools,
	}
}

// now is the time by the clock, which goes on while the machine sleeps.
func now() time.Time { return time.Now().Round(0) }

// expired says whether the view is to close by itself: nobody used it for a while, and
// there's nothing left to do about its turn.
func (m *model) expired() bool {
	return m.closeAfter > 0 && m.follower.ended && m.screen.draft == "" && now().Sub(m.touched) >= m.closeAfter &&
		(m.gone || m.screen.state == succeeded || m.follower.worker.answered(m.follower.turn))
}

// run shows the turn until it's closed.
func (m *model) run() error {
	// Ctrl+C is a key here, and closing the pane must not wait for anything.
	if _, err := tea.NewProgram(m).Run(); err != nil && !errors.Is(err, tea.ErrInterrupted) {
		return err
	}
	return m.err
}

// loaders is the loaders' next frame. Bubble Tea turns it into text as it writes it, so
// it's for the screen as last drawn.
type loaders struct{ *model }

func (l loaders) String() string { return l.screen.turn(l.frame) }

func after(d time.Duration, msg tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

func (m *model) Init() tea.Cmd {
	return func() tea.Msg { return pollMsg{} }
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.WindowSizeMsg, tea.MouseClickMsg, tea.MouseReleaseMsg, tea.MouseWheelMsg, tea.KeyPressMsg,
		tea.PasteMsg, noteMsg, pickedMsg, draftMsg:
		m.drawn = nil
	}
	switch msg.(type) {
	case tea.MouseClickMsg, tea.MouseWheelMsg, tea.KeyPressMsg, tea.PasteMsg, noteMsg, pickedMsg, draftMsg:
		m.touched, m.screen.note = now(), ""
	}
	switch msg := msg.(type) {
	case pollMsg:
		if m.frame == 0 && !m.follower.ended {
			m.frame = 1
			return m, tea.Batch(m.poll(), after(m.spin, spinMsg{}))
		}
		return m, m.poll()
	case noteMsg:
		m.screen.note = string(msg)
	case pickedMsg:
		m.screen.show(msg.hit)
	case draftMsg:
		m.screen.draft = string(msg)
	case tea.PasteMsg:
		if m.screen.replying {
			m.screen.draft += pasted(msg.Content)
		}
	case goneMsg:
		if !m.follower.ended {
			return m, nil // A reply started another turn. This goes on once that's over.
		}
		if m.expired() {
			return m.close()
		}
		if !m.gone && !disk.IsFile(m.follower.worker.files(m.follower.turn).log) {
			m.deleted()
		}
		if m.gone {
			if m.closeAfter == 0 {
				return m, nil
			}
			return m, after(max(time.Second, m.closeAfter-now().Sub(m.touched)), goneMsg{})
		}
		if m.screen.state == asking {
			m.end()
		}
		return m, after(goneEvery, goneMsg{})
	case spinMsg:
		if m.follower.ended {
			return m, nil
		}
		m.frame++
		return m, tea.Batch(tea.Raw(loaders{model: m}), after(m.spin, spinMsg{}))
	case tea.WindowSizeMsg:
		m.screen.columns, m.screen.rows = msg.Width, msg.Height
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			m.screen.press(msg.Y)
		}
	case tea.MouseReleaseMsg:
		if msg.Button == tea.MouseLeft {
			m.screen.release(msg.Y)
		}
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			m.screen.scrollBy(-wheelRows)
		} else if msg.Button == tea.MouseWheelDown {
			m.screen.scrollBy(wheelRows)
		}
	case tea.KeyPressMsg:
		if m.screen.replying {
			return m, m.typed(msg)
		}
		switch key := msg.String(); key {
		case "q":
			return m.close()
		case "r":
			m.startReply()
		case "y":
			return m, copyCmd(m.report())
		case "d":
			return m, openGit(m.tools, m.follower.worker)
		case "/":
			return m, search(m.tools, m.follower.worker, &m.follower.transcript)
		case "ctrl+c":
			if m.follower.ended {
				return m.close()
			}
			if !m.stopping {
				m.stopping = true
				w := *m.follower.worker
				w.Turn = m.follower.turn
				return m, func() tea.Msg { _, _ = w.interrupt(); return nil }
			}
		default:
			if key == "esc" && m.screen.back && !m.screen.help {
				return m.close()
			}
			m.screen.key(key)
		}
	}
	return m, nil
}

// report is how the turn ended in the agent's words, or what it said last so far.
func (m *model) report() string {
	if text := m.follower.result.text(); text != "" {
		return text
	}
	return m.follower.transcript.lastMessage()
}

// poll reads the files, and comes back in a moment unless the turn is over.
func (m *model) poll() tea.Cmd {
	var changed bool
	if changed, m.err = m.follower.poll(); m.err != nil {
		return tea.Quit
	}
	if changed {
		m.drawn = nil
	}
	if !m.follower.ended {
		return after(pollEvery, pollMsg{})
	}
	m.end()
	m.touched, m.drawn = now(), nil
	return after(goneEvery, goneMsg{})
}

// end shows how the turn ended. A question that was answered since no longer waits.
func (m *model) end() {
	r := m.follower.result
	m.screen.status, m.screen.state = footer(r), outcome(r)
	if r.State == Asking && m.follower.worker.answered(m.follower.turn) {
		m.screen.status, m.screen.state, m.drawn = bold(green("✓ answered")), succeeded, nil
	}
}

// outcome is what colours a turn that ended so, or still runs.
func outcome(r result) state {
	switch {
	case r.State == Running:
		return running
	case r.State == Asking:
		return asking
	case r.OK:
		return succeeded
	case r.State == Stopped:
		return stopped
	}
	return failed
}

// deleted keeps showing the transcript, which is all in memory, once its files are gone.
// Nothing is left to look for, to answer or to bring back.
func (m *model) deleted() {
	_ = m.follower.log.file.Close() // Frees the space the log took.
	if m.screen.state == asking {
		m.screen.state = stopped
	}
	m.screen.status += dim(" · deleted")
	m.screen.replying, m.screen.draft = false, ""
	m.closing, m.gone, m.drawn = true, true, nil
}

// ownName is how to run hench again: by its name when that finds this program, as Rex's
// rules on what may come back expect, or else by its path.
func ownName() string {
	self, err := os.Executable()
	if err != nil {
		return "hench"
	}
	found, _ := exec.LookPath("hench")
	one, _ := os.Stat(self)
	if other, err := os.Stat(found); err == nil && os.SameFile(one, other) {
		return "hench"
	}
	return self
}

// close ends the view for good, so a terminal that restarts doesn't bring it back.
func (m *model) close() (tea.Model, tea.Cmd) {
	m.closing, m.drawn = true, nil
	return m, tea.Quit
}

// message is one line on what the worker is doing, or how its turn ended.
func (m *model) message() string {
	r, t := m.follower.result, &m.follower.transcript
	switch {
	case !m.follower.ended:
		if call := t.current(); call != nil {
			return m.screen.painter().step(call)
		}
	case r.State == Stopped:
		return "stopped"
	case r.State == Asking && m.screen.state == succeeded:
		return "Answered"
	case r.State == Asking:
		return oneLine(ansi.Strip(inline(r.Question)), 160)
	case !r.OK:
		return oneLine(r.Reason, 160)
	}
	if text := firstLine(t.lastMessage()); text != "" {
		return text
	}
	if !m.follower.ended {
		return "Thinking"
	}
	return ""
}

// firstLine is the first line of a message that says something, without its markdown.
func firstLine(message string) string {
	for line := range strings.Lines(message) {
		if text := oneLine(ansi.Strip(inline(strings.TrimLeft(line, "# "))), 160); text != "" {
			return text
		}
	}
	return ""
}

func (m *model) View() tea.View {
	if m.drawn != nil {
		return *m.drawn
	}
	v := tea.NewView(strings.Join(m.screen.draw(m.frame), "\n"))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	// Rex lists its programs by these, on the phone too.
	v.WindowTitle = windowTitle(m.follower.worker)
	v.ProgramStatus = &tea.ProgramStatus{App: m.app, State: tea.ProgramStateWorking, Message: m.message()}
	if !m.closing {
		v.ProgramResume = &tea.ProgramResume{Args: []string{m.program, "attach", m.follower.worker.Name}}
	}
	switch m.screen.state {
	case succeeded:
		v.ProgramStatus.State = tea.ProgramStateDone
	case asking:
		v.ProgramStatus.State, v.ProgramStatus.Kind = tea.ProgramStateBlocked, tea.ProgramStatusKindQuestion
	case failed:
		v.ProgramStatus.State = tea.ProgramStateError
	case stopped:
		v.ProgramStatus.State = tea.ProgramStateIdle
	}
	m.drawn = &v
	return v
}

func onTerminal() bool { return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) }
