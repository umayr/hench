package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// idle fails when something of the worker still runs. Two processes on one session would
// both write to it.
func (w *worker) idle() error {
	busy, err := w.busy()
	if err == nil && busy {
		err = fmt.Errorf("%s is still running", w.Name)
	}
	return err
}

// claim makes the worker's next turn, which starts with message.
func (w *worker) claim(message []byte) error {
	w.Turn++
	// Creating the brief claims the turn: of two resumes at once, one gets it.
	name := w.files(w.Turn).brief
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is being resumed by someone else (if not, delete %s)", w.Name, name)
	} else if err != nil {
		return err
	}
	_, err = file.Write(message)
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(name)) // Or it would count as claimed.
	}
	return nil
}

// reply sends the worker a message after a turn, and returns it as it is from then on.
func (w *worker) reply(turn int, message string) (*worker, error) {
	next, err := readWorker(w.dir) // It may have changed since the view opened.
	if err != nil {
		return nil, err
	}
	if next.Turn != turn {
		return nil, fmt.Errorf("%s was sent a message since", w.Name)
	}
	if err := next.idle(); err != nil {
		return nil, err
	}
	if err := next.claim([]byte(message + "\n")); err != nil {
		return nil, err
	}
	return next, next.launch()
}

// next goes on with the worker's next turn.
func (f *follower) next(w *worker) {
	_ = f.log.file.Close()
	message, _ := os.ReadFile(w.files(w.Turn).brief)
	f.transcript.nextTurn(w.Turn, string(message))
	f.worker, f.turn, f.log = w, w.Turn, tail{path: w.files(w.Turn).log}
	f.ended, f.result = false, result{}
}

// startReply opens the box to type a message in, or says why there's none.
func (m *model) startReply() {
	f, s := m.follower, m.screen
	switch {
	case m.gone || filepath.Dir(f.worker.dir) == historyRoot():
		s.note = "It was deleted, so there's no session to go on with."
	case !f.ended:
		s.note = "It's still running. It takes a message once its turn is over."
	case f.worker.answered(f.turn):
		s.note = f.worker.Name + " was sent a message since."
	default:
		s.replying = true
	}
}

// draftMsg is the message as the editor left it.
type draftMsg string

// typed is a key while a message is written. The cursor stays at its end: for more there's
// the user's editor.
func (m *model) typed(msg tea.KeyPressMsg) tea.Cmd {
	s := m.screen
	switch msg.String() {
	case "esc", "ctrl+c":
		s.replying = false // What was typed is still there the next time.
	case "enter":
		return m.send()
	case "shift+enter", "alt+enter", "ctrl+j":
		s.draft += "\n"
	case "backspace":
		if letters := []rune(s.draft); len(letters) > 0 {
			s.draft = string(letters[:len(letters)-1])
		}
	case "ctrl+w", "alt+backspace":
		kept := strings.TrimRight(s.draft, " \n")
		s.draft = kept[:strings.LastIndexAny(kept, " \n")+1]
	case "ctrl+u":
		s.draft = ""
	case "ctrl+e":
		return m.edit()
	default:
		s.draft += clean(msg.Text)
	}
	return nil
}

// pasted is text as a terminal pastes it, with lines that end in a carriage return.
func pasted(text string) string {
	return clean(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text))
}

func (m *model) send() tea.Cmd {
	s := m.screen
	message := strings.TrimSpace(s.draft)
	if message == "" {
		return nil
	}
	w, err := m.follower.worker.reply(m.follower.turn, message)
	if err != nil {
		s.note = err.Error()
		return nil
	}
	m.follower.next(w)
	m.frame, m.stopping = 0, false
	s.replying, s.draft, s.follow = false, "", true
	s.title = header(w, w.Turn)
	s.status, s.state = s.looks[running].paint("● running"), running
	return func() tea.Msg { return pollMsg{} }
}

// edit opens the message in the user's editor. It's sent only from the box, with Enter.
func (m *model) edit() tea.Cmd {
	file, err := os.CreateTemp("", "hench-*.md")
	if err == nil {
		_, err = file.WriteString(m.screen.draft)
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		m.screen.note = err.Error()
		return nil
	}
	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi")
	return inTerminal(editor+" "+quote(file.Name()), "", nil, func(_ string, err error) tea.Msg {
		text, failed := os.ReadFile(file.Name())
		_ = os.Remove(file.Name())
		if err := errors.Join(err, failed); err != nil {
			return noteMsg("The editor failed: " + err.Error())
		}
		return draftMsg(strings.TrimSpace(clean(string(text))))
	})
}

const replyRows = 5

// composer is the message being typed, and the keys for it.
func (s *screen) composer() []string {
	const start = "  Reply: "
	var lines []string
	for line := range strings.SplitSeq(s.draft+"▏", "\n") {
		lines = append(lines, chop(line, s.columns-len(start)-2)...)
	}
	rows := replyRows
	if !s.roomy() {
		rows = 1
	}
	lines = lines[max(0, len(lines)-rows):]
	for n := range lines {
		if n == 0 {
			lines[n] = bold(start) + lines[n]
		} else {
			lines[n] = strings.Repeat(" ", len(start)) + lines[n]
		}
	}
	hint := dim("Enter send · Alt+Enter new line · Ctrl+E editor · Esc cancel")
	if s.note != "" {
		hint = bold(oneLine(s.note, 300))
	}
	return append(lines, "  "+hint)
}
