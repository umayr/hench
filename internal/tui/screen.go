package tui

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/transcript"
)

const wheelRows = 3

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

var help = [][2]string{
	{"click, Enter", "open or close"},
	{"↑ ↓", "select"},
	{"wheel, PgUp PgDn", "scroll"},
	{"g  G", "top, bottom"},
	{"/", "search"},
	{"r", "reply, once its turn is over"},
	{"y", "copy its last message"},
	{"d", "open its folder in lazygit or tig"},
	{"Shift+drag", "select text"},
	{"Ctrl+C", "stop the worker"},
	{"q", "close the view"},
}

// screen is what's shown: which rows, which call is selected, and whether the view
// follows new output. It knows nothing of the terminal, so tests can drive it.
type screen struct {
	looks         looks
	cwd, title    string
	transcript    *transcript.Transcript
	columns, rows int

	top      int
	follow   bool
	selected *transcript.Item
	pressed  int
	status   string
	state    transcript.State
	help     bool
	back     bool // It was opened from the list, and Esc goes back there.
	note     string
	replying bool // A message to the worker is being typed.
	draft    string
	found    string // What was searched for, and in which item.
	foundIn  *transcript.Item
	cache    map[*transcript.Item]cached
	loaders  []loader
}

// loader is where the last drawing has one, and the state of its row.
type loader struct {
	x, y  int
	state transcript.State
}

type cached struct {
	key  string
	rows []row
}

func newScreen(t *transcript.Transcript, l looks, cwd, title string) *screen {
	return &screen{
		looks: l, cwd: cwd, title: title, transcript: t, columns: 80, rows: 24, follow: true, pressed: -1,
		status: l[transcript.Running].paint("● running"), state: transcript.Running, cache: map[*transcript.Item]cached{},
	}
}

func (s *screen) painter() painter { return painter{looks: s.looks, cwd: s.cwd, width: s.columns} }

// layout is all rows. A long transcript is redrawn often but few of its items
// change, so each item's rows are kept until something in it does.
func (s *screen) layout() []row {
	p := s.painter()
	return layout(s.transcript.Items, func(i *transcript.Item) []row {
		var key strings.Builder
		fmt.Fprint(&key, s.columns, i.Active, len(i.Text))
		for n := -1; n < len(i.Calls); n++ {
			each := i
			if n >= 0 {
				each = i.Calls[n]
			}
			fmt.Fprint(&key, " ", each.Open, each.State(), len(each.Result()), len(each.Title), len(each.Input), each.Answered)
		}
		hit, found := s.cache[i]
		if !found || hit.key != key.String() {
			hit = cached{key: key.String(), rows: p.rows(i)}
			s.cache[i] = hit
		}
		return hit.rows
	})
}

// The footer is padded and set apart like a step, unless the pane is short.
func (s *screen) roomy() bool { return s.rows >= 15 }

// The help opens below the footer; a short pane shows what fits of it.
func (s *screen) helpRows() int {
	if !s.help {
		return 0
	}
	return max(0, min(len(help)+2, s.rows-8))
}

// On the bottom edge the footer needs no row below its text: Rex stretches the last
// row's background into its own margin, which pads it.
func (s *screen) footRows() int {
	rows := 1
	if s.replying {
		rows = len(s.composer())
	}
	if !s.roomy() {
		return rows
	}
	if s.helpRows() > 0 {
		rows++
	}
	return rows + 2
}

func (s *screen) height() int { return max(1, s.rows-1-s.footRows()-s.helpRows()) }

func (s *screen) scrollTo(next, count int) {
	last := max(0, count-s.height())
	s.top = max(0, min(next, last))
	s.follow = s.top == last
}

func (s *screen) scrollBy(rows int) {
	count := len(s.layout())
	s.settle(count)
	s.scrollTo(s.top+rows, count)
}

// settle moves to the end when following.
func (s *screen) settle(count int) {
	if s.follow {
		s.scrollTo(math.MaxInt, count)
	}
}

func (s *screen) toggle(i *transcript.Item) {
	if i == nil || i.IsMessage() {
		return
	}
	s.settle(len(s.layout()))
	i.Open = !i.Open
	s.selected = i
	all := s.layout()
	at := 0
	for all[at].item != i {
		at++
	}
	// Keep the clicked line still, unless closing left it above the screen.
	s.scrollTo(min(s.top, at), len(all))
	if i.Open {
		s.follow = false
	}
}

// show opens what a line that was searched for is in, and scrolls to it.
func (s *screen) show(h hit) {
	items := s.transcript.Items
	if h.item >= len(items) {
		return
	}
	at := items[h.item]
	at.Open = !at.IsMessage()
	if h.call >= 0 && h.call < len(at.Calls) && len(at.Calls) > 1 {
		at = at.Calls[h.call]
		at.Open = true
	}
	if !at.IsMessage() {
		s.selected = at
	}
	all := s.layout()
	line := slices.IndexFunc(all, func(r row) bool { return r.item == at })
	s.found, s.foundIn = "", nil
	// A long line is wrapped, sooner or later depending on where it is.
	for _, width := range []int{s.columns - 12, 40, 20} {
		text := ansi.Truncate(h.text, max(1, width), "")
		if n := slices.IndexFunc(all, func(r row) bool { return r.item == at && strings.Contains(ansi.Strip(r.text), text) }); n >= 0 {
			line, s.found, s.foundIn = n, text, at
			break
		}
	}
	s.scrollTo(line-s.height()/3, len(all))
}

func (s *screen) selectBy(step int) {
	all := s.layout()
	var lines []int
	at := -1
	for n, r := range all {
		if r.first {
			if r.item == s.selected {
				at = len(lines)
			}
			lines = append(lines, n)
		}
	}
	if len(lines) == 0 {
		return
	}
	if at < 0 {
		at = len(lines) - 1
	} else {
		at = max(0, min(len(lines)-1, at+step))
	}
	line := lines[at]
	s.selected = all[line].item
	s.settle(len(all))
	if line <= s.top {
		s.scrollTo(line-1, len(all))
	} else if line >= s.top+s.height()-1 {
		s.scrollTo(line-s.height()+2, len(all))
	}
}

func (s *screen) press(y int) { s.pressed = y }

// release opens what was clicked. A drag, the title and the footer open nothing.
func (s *screen) release(y int) {
	if y != s.pressed || y < 1 || y > s.height() {
		return
	}
	all := s.layout()
	s.settle(len(all))
	if at := s.top + y - 1; at < len(all) {
		s.toggle(all[at].item)
	}
}

func (s *screen) key(name string) {
	switch name {
	case "?":
		s.help = !s.help
	case "esc":
		s.help = false
	case "up", "k":
		s.selectBy(-1)
	case "down", "j":
		s.selectBy(1)
	case "enter", "space":
		s.toggle(s.selected)
	case "pgup":
		s.scrollBy(-s.height())
	case "pgdown":
		s.scrollBy(s.height())
	case "g", "home":
		s.scrollTo(0, len(s.layout()))
	case "G", "end":
		s.scrollTo(math.MaxInt, len(s.layout()))
	}
}

// spin swaps the mark of a running row at y, and only the mark, for a frame of the
// loader.
func (s *screen) spin(text string, frame, y int) string {
	mark := "\x1b[" + s.looks[transcript.Running].fore + "m●"
	before, after, found := strings.Cut(text, mark)
	if !found || strings.TrimSpace(before) != "" {
		return text
	}
	at := loader{x: len(before), y: y, state: s.state}
	if y > 0 && y <= s.height() {
		at.state = transcript.Running
	}
	s.loaders = append(s.loaders, at)
	return before + strings.TrimSuffix(mark, "●") + spinner[frame%len(spinner)] + after
}

// turn moves the loaders on to frame without drawing anything else. Drawing the whole
// screen for each frame costs ten times as much.
func (s *screen) turn(frame int) string { return s.looks.turn(s.loaders, frame) }

func (l looks) turn(all []loader, frame int) string {
	var out strings.Builder
	for _, each := range all {
		glyph := row{text: l[transcript.Running].paint(spinner[frame%len(spinner)]), state: each.state}
		out.WriteString(ansi.SaveCursor + ansi.CursorPosition(each.x+1, each.y+1) + l.paint(glyph, 1) + ansi.RestoreCursor)
	}
	return out.String()
}

// draw is the screen's lines, with the loaders at frame.
func (s *screen) draw(frame int) []string {
	all := s.layout()
	s.loaders = s.loaders[:0]
	if s.follow {
		s.settle(len(all))
	} else {
		s.top = min(s.top, max(0, len(all)-1))
	}
	lines := []string{ansi.Truncate(s.title, s.columns, "")}
	for n := range s.height() {
		if s.top+n >= len(all) {
			lines = append(lines, "")
			continue
		}
		r := all[s.top+n]
		if r.state == transcript.Running {
			r.text = s.spin(r.text, frame, n+1)
		}
		if r.first && r.item == s.selected {
			r.text = bold("› ") + strings.TrimPrefix(r.text, "  ")
		} else if s.found != "" && r.item == s.foundIn && strings.Contains(ansi.Strip(r.text), s.found) {
			r.text = yellow("▌ ") + strings.TrimPrefix(r.text, "  ")
		}
		lines = append(lines, s.looks.paint(r, s.columns))
	}
	lines = append(lines, s.footer(frame, len(all)-s.top-s.height())...)
	if rows := s.helpRows(); rows > 0 {
		text := []string{""}
		for _, line := range help {
			if s.back && line[0] == "q" {
				line = [2]string{"q, Esc", "back to the list"}
			}
			text = append(text, "  "+bold(line[0]+strings.Repeat(" ", 18-ansi.StringWidth(line[0])))+dim(line[1]))
		}
		lines = append(lines, append(text, "")[:rows]...)
	}
	return lines
}

func (s *screen) footer(frame, below int) []string {
	y := s.height() + 1
	if s.roomy() {
		y += 2
	}
	left := s.spin("  "+s.status, frame, y)
	if s.note != "" {
		left += dim(" · ") + bold(oneLine(s.note, 300))
	} else if below > 0 {
		left += dim(fmt.Sprintf(" · ↓ %d more", below))
	}
	right := "? help"
	if s.help {
		right = "? close help"
	} else if s.back {
		right = "Esc back · ? help"
	}
	if s.state == transcript.Asking {
		right = "r reply · " + right
	}
	if space := s.columns - ansi.StringWidth(left) - ansi.StringWidth(right) - 2; space > 0 {
		left += strings.Repeat(" ", space) + dim(right)
	}
	lines := []string{left}
	if s.replying {
		lines = s.composer()
	}
	for n, line := range lines {
		lines[n] = s.looks.paint(row{text: ansi.Truncate(line, s.columns, "…"), state: s.state}, s.columns)
	}
	if !s.roomy() {
		return lines
	}
	pad := s.looks.paint(row{state: s.state}, s.columns)
	return append(append([]string{"", pad}, lines...), pad)[:s.footRows()]
}
