package tui

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// The programs that hench hands the terminal to for a while: one for git, one to search
// with and the user's editor.

// noteMsg is something to say in the footer until the next key.
type noteMsg string

// inTerminal runs a shell command that takes the terminal over. With input, what the
// command prints is its answer; otherwise that goes to the terminal too.
func inTerminal(command, dir string, input io.Reader, done func(out string, err error) tea.Msg) tea.Cmd {
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	var out bytes.Buffer
	if input != nil {
		cmd.Stdin, cmd.Stdout = input, &out
		// fzf quotes the lines it puts in a preview's command, for the shell this names.
		// They hold whatever a worker read, so that shell is one it's sure to quote right for.
		cmd.Env = append(os.Environ(), "SHELL=/bin/sh")
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if closer, ok := input.(io.Closer); ok {
			_ = closer.Close() // Whoever still writes to it can stop.
		}
		var failed *exec.ExitError
		if errors.As(err, &failed) && failed.ExitCode() == 127 {
			program, _, _ := strings.Cut(strings.TrimSpace(command), " ")
			//lint:ignore ST1005 It's shown as it is, among other sentences.
			err = fmt.Errorf("%s isn't installed.", program)
		}
		return done(out.String(), err)
	})
}

// openGit shows a worker's folder in the user's git program.
func openGit(t config.Tools, w *worker.Worker) tea.Cmd {
	say := func(text string) tea.Cmd { return func() tea.Msg { return noteMsg(text) } }
	command := t.Git
	if command == "auto" {
		command = ""
		for _, name := range []string{"lazygit", "tig"} {
			if _, err := exec.LookPath(name); err == nil {
				command = name
				break
			}
		}
	}
	if command == "" {
		return say("Install lazygit or tig, or name another in the settings, as git under [tools].")
	}
	if info, err := os.Stat(w.Cwd); err != nil || !info.IsDir() {
		return say("Its folder is gone.")
	}
	return inTerminal(command, w.Cwd, nil, func(_ string, err error) tea.Msg {
		if err != nil {
			return noteMsg(err.Error())
		}
		return noteMsg("")
	})
}

// copyCmd puts text on the clipboard. Over SSH pbcopy's is the wrong machine's, so there,
// and where there is no pbcopy, the terminal is asked to.
func copyCmd(text string) tea.Cmd {
	if strings.TrimSpace(text) == "" {
		return func() tea.Msg { return noteMsg("There's nothing to copy yet.") }
	}
	program, err := exec.LookPath("pbcopy")
	if err != nil || os.Getenv("SSH_CONNECTION") != "" {
		// Terminals don't say whether they did.
		return tea.Batch(tea.SetClipboard(text), func() tea.Msg { return noteMsg("Asked the terminal to copy its last message.") })
	}
	return func() tea.Msg {
		cmd := exec.Command(program)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err != nil {
			return noteMsg("Could not copy: " + err.Error())
		}
		return noteMsg("Copied its last message.")
	}
}

// hit is a line of a transcript: which item it's in, and which of that one's calls, or -1.
type hit struct {
	dir        string // The worker's, from the state folder.
	item, call int
	text       string
}

// line is what the search program gets for it. It shows what's after the first tab.
func (h hit) line(name string) string {
	if name != "" {
		name += "\t"
	}
	return fmt.Sprintf("%s:%d:%d\t%s%s\n", h.dir, h.item, h.call, name, h.text)
}

func parseHit(line string) (hit, bool) {
	line = strings.TrimRight(line, "\n")
	id, _, _ := strings.Cut(line, "\t")
	parts := strings.Split(id, ":")
	if len(parts) != 3 {
		return hit{}, false
	}
	item, err := strconv.Atoi(parts[1])
	call, failed := strconv.Atoi(parts[2])
	return hit{dir: parts[0], item: item, call: call, text: line[strings.LastIndexByte(line, '\t')+1:]}, err == nil && failed == nil && item >= 0
}

// inState is a worker's folder, from the state folder.
func inState(w *worker.Worker) string {
	rel, _ := filepath.Rel(worker.Root(), w.Dir)
	return rel
}

// eachLine gives every line of the transcript as the view would show it with all of it open,
// but not wrapped.
func eachLine(t *transcript.Transcript, w *worker.Worker, each func(hit)) {
	p := painter{cwd: w.Cwd, width: 1 << 20}
	dir := inState(w)
	add := func(at, in int, text string) {
		if text = strings.TrimSpace(clean(text)); text != "" {
			each(hit{dir: dir, item: at, call: in, text: text})
		}
	}
	addCall := func(at, in int, call *transcript.Item) {
		if about := p.about(call); !strings.HasPrefix(about, "$ ") { // The command itself comes next.
			add(at, in, toolName(call.Name)+" "+about)
		}
		for _, row := range p.detail(call, "") {
			if text, found := strings.CutPrefix(ansi.Strip(row), "  │ "); found {
				add(at, in, text)
			}
		}
	}
	for n, i := range t.Items {
		if i.IsCall {
			addCall(n, -1, i)
			continue
		}
		for _, text := range markdown(i.Text, p.width) {
			add(n, -1, text)
		}
		for m, call := range i.Calls {
			addCall(n, m, call)
		}
	}
}

type pickedMsg struct{ hit }

// pick has the user choose one of the lines in input.
func pick(t config.Tools, input io.Reader) tea.Cmd {
	return inTerminal(t.Search, "", input, func(out string, err error) tea.Msg {
		if h, ok := parseHit(out); ok && err == nil {
			return pickedMsg{hit: h}
		}
		// It exits with 1 when nothing matched, and 130 when it was closed.
		var failed *exec.ExitError
		if err == nil || errors.As(err, &failed) && (failed.ExitCode() == 1 || failed.ExitCode() == 130) {
			return noteMsg("")
		}
		return noteMsg(err.Error())
	})
}

// search looks through one transcript.
func search(t config.Tools, w *worker.Worker, in *transcript.Transcript) tea.Cmd {
	// All of it is read here, since the transcript may grow meanwhile.
	var all strings.Builder
	eachLine(in, w, func(h hit) { all.WriteString(h.line("")) })
	return pick(t, strings.NewReader(all.String()))
}

// searchAll looks through those of all the workers. They are read while the user types.
func searchAll(t config.Tools, all []*worker.Worker) tea.Cmd {
	reader, writer := io.Pipe()
	go func() {
		out := bufio.NewWriter(writer)
		var err error
		for _, w := range all {
			f := transcript.NewFollower(w, 1, w.Turn)
			f.Log.Each(f.Transcript.AddLine)
			f.Log.Close()
			eachLine(&f.Transcript, w, func(h hit) {
				if err == nil {
					_, err = out.WriteString(h.line(w.Name))
				}
			})
			if err != nil {
				return
			}
		}
		_ = out.Flush()
		_ = writer.Close()
	}()
	return pick(t, reader)
}
