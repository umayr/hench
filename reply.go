package main

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/umayr/hench/internal/proc"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"

	tea "charm.land/bubbletea/v2"
)

// startReply opens the box to type a message in, or says why there's none.
func (m *model) startReply() {
	f, s := m.follower, m.screen
	switch {
	case m.gone || filepath.Dir(f.Worker.Dir) == worker.HistoryRoot():
		s.note = "It was deleted, so there's no session to go on with."
	case !f.Ended:
		s.note = "It's still running. It takes a message once its turn is over."
	case f.Worker.Answered(f.Turn):
		s.note = f.Worker.Name + " was sent a message since."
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
	w, err := m.follower.Worker.Reply(m.follower.Turn, message)
	if err != nil {
		s.note = err.Error()
		return nil
	}
	m.follower.Next(w)
	m.frame, m.stopping = 0, false
	s.replying, s.draft, s.follow = false, "", true
	s.title = header(w, w.Turn)
	s.status, s.state = s.looks[transcript.Running].paint("● running"), transcript.Running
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
	return inTerminal(editor+" "+proc.Quote(file.Name()), "", nil, func(_ string, err error) tea.Msg {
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
