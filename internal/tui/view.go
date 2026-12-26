package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// Show shows a turn in this terminal until it's over and closed, or closed earlier.
// Without a terminal it waits for the end and prints the turn.
func Show(out io.Writer, w *worker.Worker, first, turn int, c *config.Config) error {
	f := transcript.NewFollower(w, first, turn)
	title := header(w, turn)
	l := looksOf(c.View)
	columns := 80
	if OnTerminal() {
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
		for !f.Ended {
			if _, err := f.Poll(); err != nil {
				return err
			}
			if !f.Ended {
				time.Sleep(worker.PollEvery)
			}
		}
	}
	// Leaves the transcript, with the calls opened there, in the scrollback.
	fmt.Fprintln(out, title+"\n")
	for _, r := range layout(f.Transcript.Items, painter{looks: l, cwd: w.Cwd, width: columns}.rows) {
		fmt.Fprintln(out, l.paint(r, 0))
	}
	if f.Ended {
		fmt.Fprintln(out, "\n"+footer(f.Result))
	} else {
		fmt.Fprintf(out, "\n%s is still running. Watch it again with: hench attach %[1]s\n", w.Name)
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
	follower *transcript.Follower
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

func newModel(f *transcript.Follower, title string, c *config.Config) *model {
	return &model{
		follower: f, screen: newScreen(&f.Transcript, looksOf(c.View), f.Worker.Cwd, title),
		spin: time.Duration(c.View.SpinnerMS) * time.Millisecond, program: ownName(), app: c.App(f.Worker.Agent),
		touched: now(), tools: c.Tools,
	}
}

// now is the time by the clock, which goes on while the machine sleeps.
func now() time.Time { return time.Now().Round(0) }

// expired says whether the view is to close by itself: nobody used it for a while, and
// there's nothing left to do about its turn.
func (m *model) expired() bool {
	return m.closeAfter > 0 && m.follower.Ended && m.screen.draft == "" && now().Sub(m.touched) >= m.closeAfter &&
		(m.gone || m.screen.state == transcript.Succeeded || m.follower.Worker.Answered(m.follower.Turn))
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
		if m.frame == 0 && !m.follower.Ended {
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
		if !m.follower.Ended {
			return m, nil // A reply started another turn. This goes on once that's over.
		}
		if m.expired() {
			return m.close()
		}
		if !m.gone && !disk.IsFile(m.follower.Worker.Files(m.follower.Turn).Log) {
			m.deleted()
		}
		if m.gone {
			if m.closeAfter == 0 {
				return m, nil
			}
			return m, after(max(time.Second, m.closeAfter-now().Sub(m.touched)), goneMsg{})
		}
		if m.screen.state == transcript.Asking {
			m.end()
		}
		return m, after(goneEvery, goneMsg{})
	case spinMsg:
		if m.follower.Ended {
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
			return m, openGit(m.tools, m.follower.Worker)
		case "/":
			return m, search(m.tools, m.follower.Worker, &m.follower.Transcript)
		case "ctrl+c":
			if m.follower.Ended {
				return m.close()
			}
			if !m.stopping {
				m.stopping = true
				w := *m.follower.Worker
				w.Turn = m.follower.Turn
				return m, func() tea.Msg { _, _ = w.Interrupt(); return nil }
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
	if text := m.follower.Result.Text(); text != "" {
		return text
	}
	return m.follower.Transcript.LastMessage()
}

// poll reads the files, and comes back in a moment unless the turn is over.
func (m *model) poll() tea.Cmd {
	var changed bool
	if changed, m.err = m.follower.Poll(); m.err != nil {
		return tea.Quit
	}
	if changed {
		m.drawn = nil
	}
	if !m.follower.Ended {
		return after(worker.PollEvery, pollMsg{})
	}
	m.end()
	m.touched, m.drawn = now(), nil
	return after(goneEvery, goneMsg{})
}

// end shows how the turn ended. A question that was answered since no longer waits.
func (m *model) end() {
	r := m.follower.Result
	m.screen.status, m.screen.state = footer(r), outcome(r)
	if r.State == worker.Asking && m.follower.Worker.Answered(m.follower.Turn) {
		m.screen.status, m.screen.state, m.drawn = bold(green("✓ answered")), transcript.Succeeded, nil
	}
}

// outcome is what colours a turn that ended so, or still runs.
func outcome(r worker.Result) transcript.State {
	switch {
	case r.State == worker.Running:
		return transcript.Running
	case r.State == worker.Asking:
		return transcript.Asking
	case r.OK:
		return transcript.Succeeded
	case r.State == worker.Stopped:
		return transcript.Stopped
	}
	return transcript.Failed
}

// deleted keeps showing the transcript, which is all in memory, once its files are gone.
// Nothing is left to look for, to answer or to bring back.
func (m *model) deleted() {
	m.follower.Log.Close() // Frees the space the log took.
	if m.screen.state == transcript.Asking {
		m.screen.state = transcript.Stopped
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
	r, t := m.follower.Result, &m.follower.Transcript
	switch {
	case !m.follower.Ended:
		if call := t.Current(); call != nil {
			return m.screen.painter().step(call, 160)
		}
	case r.State == worker.Stopped:
		return "stopped"
	case r.State == worker.Asking && m.screen.state == transcript.Succeeded:
		return "Answered"
	case r.State == worker.Asking:
		return oneLine(ansi.Strip(inline(r.Question)), 160)
	case !r.OK:
		return oneLine(r.Reason, 160)
	}
	if text := firstLine(t.LastMessage()); text != "" {
		return cut(text, 160)
	}
	if !m.follower.Ended {
		return "Thinking"
	}
	return ""
}

// aLine is as much of a line as a wide terminal has room for. What's drawn is cut to fit.
const aLine = 400

// firstLine is the first line of a message that says something, without its markdown.
func firstLine(message string) string {
	for line := range strings.Lines(message) {
		if text := oneLine(ansi.Strip(inline(strings.TrimLeft(line, "# "))), aLine); text != "" {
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
	v.WindowTitle = windowTitle(m.follower.Worker)
	v.ProgramStatus = &tea.ProgramStatus{App: m.app, State: tea.ProgramStateWorking, Message: m.message()}
	if !m.closing {
		v.ProgramResume = &tea.ProgramResume{Args: []string{m.program, "attach", m.follower.Worker.Name}}
	}
	switch m.screen.state {
	case transcript.Succeeded:
		v.ProgramStatus.State = tea.ProgramStateDone
	case transcript.Asking:
		v.ProgramStatus.State, v.ProgramStatus.Kind = tea.ProgramStateBlocked, tea.ProgramStatusKindQuestion
	case transcript.Failed:
		v.ProgramStatus.State = tea.ProgramStateError
	case transcript.Stopped:
		v.ProgramStatus.State = tea.ProgramStateIdle
	}
	m.drawn = &v
	return v
}

// OnTerminal says whether someone can see and type here.
func OnTerminal() bool { return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) }
