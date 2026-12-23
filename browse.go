package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// entry is a worker in the list.
type entry struct {
	worker  *worker
	state   state
	took    time.Duration
	when    time.Time // When its turn ended or, while it runs, started.
	about   string
	deleted bool

	model, folder string
}

func newEntry(w *worker, deleted bool) (*entry, error) {
	r, err := w.status(w.Turn)
	if err != nil {
		return nil, err
	}
	files := w.files(w.Turn)
	e := &entry{
		worker: w, state: r.state(), took: time.Duration(r.DurationMS) * time.Millisecond,
		about: firstLine(r.Report), deleted: deleted,
	}
	e.model, e.folder = place(w)
	stamps := []string{files.result, files.log, files.brief}
	switch e.state {
	case running:
		brief, _ := os.ReadFile(files.brief)
		e.about, stamps = firstLine(string(brief)), stamps[2:]
	case asking:
		e.about = firstLine(r.Question)
	case failed:
		e.about = firstLine(r.Reason)
	}
	for _, file := range stamps {
		if info, err := os.Stat(file); err == nil {
			e.when = info.ModTime()
			break
		}
	}
	return e, nil
}

func (e *entry) status() string {
	switch {
	case e.deleted:
		return "deleted" // The mark still says how it ended.
	case e.state == asking:
		return "needs answer"
	case e.state == running:
		return "running"
	case e.state == failed:
		return "failed"
	case e.state == stopped:
		return "stopped"
	}
	return "finished"
}

// rank puts what needs someone first, and what's deleted last.
func (e *entry) rank() int {
	switch {
	case e.deleted:
		return 3
	case e.state == asking:
		return 0
	case e.state == running:
		return 1
	}
	return 2
}

// place is what a worker runs on, without Pi's provider, and where. A worktree, mostly by
// the worker's name, is just the repository.
func place(w *worker) (model, folder string) {
	model = w.Model[strings.LastIndexByte(w.Model, '/')+1:]
	if model == "" {
		model = w.Agent
	}
	home, _ := os.UserHomeDir()
	folder, _, _ = strings.Cut(strings.Replace(w.Cwd, home, "~", 1), "/.worktree/")
	return clean(model), clean(folder)
}

// has says whether every word of a filter is somewhere in the entry.
func (e *entry) has(filter string) bool {
	if filter == "" {
		return true
	}
	all := strings.ToLower(strings.Join([]string{e.worker.Name, e.worker.Agent, e.worker.Model, e.worker.Cwd, e.status(), e.about}, " "))
	for word := range strings.FieldsSeq(strings.ToLower(filter)) {
		if !strings.Contains(all, word) {
			return false
		}
	}
	return true
}

// rough is a duration to the minute, as `5m`, `3h` or `2d`.
func rough(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// minutes is how long a turn took, as `14m` or `1h 9m`.
func minutes(d time.Duration) string {
	if d <= 0 {
		return ""
	} else if d < time.Hour {
		return rough(d)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}

// browser is the list of workers as a Bubble Tea program. A transcript is a program of
// its own, run in between.
type browser struct {
	looks         looks
	columns, rows int
	entries       []*entry
	history       []*entry
	historyAt     time.Time // The history as of when.
	filter        string
	selected      string // The folder of the selected worker.
	top           int
	pressed       int
	chosen        *entry
	err           error

	spin     time.Duration
	frame    int
	spinning bool
	loaders  []loader
	drawn    *tea.View // What's drawn, until something but the loaders changes.
}

type refreshMsg struct{}

// listLoaders is the next frame of the list's loaders, as loaders is for a transcript.
type listLoaders struct{ *browser }

func (l listLoaders) String() string { return l.looks.turn(l.loaders, l.frame) }

// How often the list is read again. Each time is a few small files for every worker.
const refreshEvery = 2 * time.Second

func newBrowser(v viewConfig) *browser {
	return &browser{looks: v.looks(), columns: 80, rows: 24, pressed: -1, spin: time.Duration(v.SpinnerMS) * time.Millisecond}
}

// load reads the workers. The history only changes when its folder does.
func (b *browser) load() error {
	read := func(dir string, deleted bool) ([]*entry, error) {
		all, err := workersIn(dir)
		var entries []*entry
		for _, w := range all {
			e, failed := newEntry(w, deleted)
			if failed != nil {
				return nil, failed
			}
			entries = append(entries, e)
		}
		return entries, err
	}
	if info, err := os.Stat(historyRoot()); err != nil {
		b.history, b.historyAt = nil, time.Time{}
	} else if !info.ModTime().Equal(b.historyAt) {
		if b.history, err = read(historyRoot(), true); err != nil {
			return err
		}
		b.historyAt = info.ModTime()
	}
	live, err := read(stateRoot(), false)
	if err != nil {
		return err
	}
	b.entries = append(live, b.history...)
	slices.SortStableFunc(b.entries, func(x, y *entry) int {
		return cmp.Or(x.rank()-y.rank(), y.when.Compare(x.when))
	})
	return nil
}

func (b *browser) shown() []*entry {
	var shown []*entry
	for _, e := range b.entries {
		if e.has(b.filter) {
			shown = append(shown, e)
		}
	}
	return shown
}

func (b *browser) running() bool {
	return slices.ContainsFunc(b.entries, func(e *entry) bool { return e.state == running })
}

// at is where the selected worker is among those shown, or the first when it isn't.
func (b *browser) at(shown []*entry) int {
	return max(0, slices.IndexFunc(shown, func(e *entry) bool { return e.worker.dir == b.selected }))
}

func (b *browser) selectBy(step int) {
	if shown := b.shown(); len(shown) > 0 {
		b.selected = shown[max(0, min(len(shown)-1, b.at(shown)+step))].worker.dir
	}
}

// Like a transcript's, a short pane leaves out what only sets things apart.
func (b *browser) roomy() bool { return b.rows >= 15 }

// headRows are the title and the columns' names, which stay as the list scrolls.
func (b *browser) headRows() int {
	if b.roomy() {
		return 4
	}
	return 1
}

func (b *browser) height() int {
	if b.roomy() {
		return b.rows - b.headRows() - 3
	}
	return max(1, b.rows-b.headRows()-1)
}

func (b *browser) Init() tea.Cmd {
	b.spinning, b.drawn = false, nil // Its ticks ended with the program before.
	return func() tea.Msg { return refreshMsg{} }
}

func (b *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, only := msg.(spinMsg); !only {
		b.drawn = nil
	}
	switch msg := msg.(type) {
	case refreshMsg:
		if b.err = b.load(); b.err != nil {
			return b, tea.Quit
		}
		next := after(refreshEvery, refreshMsg{})
		if !b.spinning && b.running() {
			b.spinning = true
			return b, tea.Batch(next, after(b.spin, spinMsg{}))
		}
		return b, next
	case spinMsg:
		if b.spinning = b.running(); !b.spinning {
			return b, nil
		}
		b.frame++
		if len(b.loaders) == 0 { // They're scrolled or filtered away.
			return b, after(b.spin, spinMsg{})
		}
		return b, tea.Batch(tea.Raw(listLoaders{b}), after(b.spin, spinMsg{}))
	case tea.WindowSizeMsg:
		b.columns, b.rows = msg.Width, msg.Height
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			b.selectBy(-1)
		} else if msg.Button == tea.MouseWheelDown {
			b.selectBy(1)
		}
	case tea.MouseClickMsg:
		b.pressed = -1
		if msg.Button == tea.MouseLeft {
			b.pressed = msg.Y
		}
	case tea.MouseReleaseMsg:
		if msg.Button == tea.MouseLeft && msg.Y == b.pressed {
			return b.open(b.entryAt(msg.Y))
		}
	case tea.KeyPressMsg:
		return b.key(msg)
	}
	return b, nil
}

func (b *browser) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch name := msg.String(); {
	case name == "ctrl+c", b.filter == "" && (name == "q" || name == "esc"):
		return b, tea.Quit
	case name == "esc", name == "ctrl+u":
		b.filter = ""
	case name == "enter":
		if shown := b.shown(); len(shown) > 0 {
			return b.open(shown[b.at(shown)])
		}
	case name == "up", name == "ctrl+p":
		b.selectBy(-1)
	case name == "down", name == "ctrl+n":
		b.selectBy(1)
	case name == "pgup":
		b.selectBy(-b.height() / 2)
	case name == "pgdown":
		b.selectBy(b.height() / 2)
	case name == "home":
		b.selectBy(-len(b.entries))
	case name == "end":
		b.selectBy(len(b.entries))
	case name == "backspace":
		if letters := []rune(b.filter); len(letters) > 0 {
			b.filter = string(letters[:len(letters)-1])
		}
	case msg.Text != "":
		b.filter += clean(msg.Text)
	}
	return b, nil
}

func (b *browser) open(e *entry) (tea.Model, tea.Cmd) {
	if e == nil {
		return b, nil
	}
	b.chosen, b.selected = e, e.worker.dir
	return b, tea.Quit
}

// listed is a line of the list: the first or second of a worker, or empty.
type listed struct {
	entry  *entry
	second bool
}

// table is how wide each column is. One that isn't shown has no width: a pane that's too
// narrow for the summary has it on a second line.
type table struct{ name, status, model, folder, summary, took, ended int }

const (
	gap        = "   "
	leastAbout = 40
	leastPlace = 8
	leastName  = 12
)

// table fits the columns to all the workers, so that a filter doesn't move them.
func (b *browser) table() table {
	t := table{name: len("Worker"), status: len("finished"), model: len("Model"), folder: len("Folder"), took: len("Took"), ended: len("59m ago")}
	for _, e := range b.entries {
		took := e.took
		if e.state == running {
			took = time.Since(e.when)
		}
		if took >= 10*time.Hour {
			t.took = len("10h 59m")
		} else if took >= time.Hour {
			t.took = max(t.took, len("1h 59m"))
		}
		t.name = min(24, max(t.name, ansi.StringWidth(e.worker.Name)))
		t.status = max(t.status, len(e.status()))
		t.model = min(16, max(t.model, ansi.StringWidth(e.model)))
		t.folder = min(32, max(t.folder, ansi.StringWidth(e.folder)))
	}
	// The mark is before them and a margin after.
	rest := b.columns - 4 - 2 - (t.name + t.status + t.model + t.folder + t.took + t.ended + 5*len(gap))
	if rest-len(gap) >= leastAbout {
		t.summary = rest - len(gap)
		return t
	}
	enough := min(t.name, leastName)
	t.folder += rest
	if t.folder < leastPlace {
		t.folder, t.took = t.folder+t.took+len(gap), 0
	}
	if t.folder < leastPlace {
		t.name, t.folder = t.name+t.folder+len(gap), 0
	}
	if t.name < enough {
		t.name, t.model = t.name+t.model+len(gap), 0
	}
	t.name = max(1, t.name)
	return t
}

// row puts text in the columns. The times are on the right of theirs.
func (t table) row(name, status, model, folder, summary, took, ended string) string {
	var cells []string
	for _, cell := range []struct {
		text  string
		width int
		right bool
	}{
		{name, t.name, false}, {status, t.status, false}, {model, t.model, false},
		{folder, t.folder, false}, {summary, t.summary, false}, {took, t.took, true}, {ended, t.ended, true},
	} {
		if cell.width == 0 {
			continue
		}
		text := cut(cell.text, cell.width)
		space := strings.Repeat(" ", max(0, cell.width-ansi.StringWidth(text)))
		if cell.right {
			cells = append(cells, space+text)
		} else {
			cells = append(cells, text+space)
		}
	}
	return strings.Join(cells, gap)
}

func (b *browser) lines(shown []*entry, t table) []listed {
	var all []listed
	if b.roomy() {
		all = append(all, listed{})
	}
	for _, e := range shown {
		all = append(all, listed{entry: e})
		if t.summary == 0 {
			all = append(all, listed{entry: e, second: true})
		}
		if b.roomy() {
			all = append(all, listed{})
		}
	}
	return all
}

// text is a line ready to print. Only those on the screen are, since a long list is drawn
// again for each step of the wheel.
func (b *browser) text(l listed, selected bool, t table) string {
	e := l.entry
	if e == nil {
		return ""
	}
	summary := e.about
	if !selected {
		summary = dim(summary)
	}
	if l.second {
		return "   " + cut(summary, b.columns-6)
	}
	took, ended := e.took, rough(time.Since(e.when))+" ago"
	if e.state == running {
		took, ended = time.Since(e.when), "–"
	}
	look := b.looks[e.state]
	status := dim(e.status())
	if !e.deleted && (e.state == asking || e.state == running || e.state == failed) {
		status = look.paint(e.status())
	}
	mark := look.mark
	if e.state == running {
		mark = spinner[b.frame%len(spinner)]
	}
	return " " + look.paint(mark) + " " +
		t.row(bold(clean(e.worker.Name)), status, dim(e.model), dim(e.folder), summary, dim(minutes(took)), dim(ended))
}

// card is a line of the selected worker, a column in from both sides. The padding is half
// a row, so that it doesn't touch the workers above and below.
func (b *browser) card(l listed, first bool, state state, t table) string {
	width := max(1, b.columns-2)
	if l.entry == nil {
		half := "▀"
		if first {
			half = "▄"
		}
		return " " + style("3"+b.looks[state].back[1:], "39", strings.Repeat(half, width))
	}
	pointer := " "
	if !l.second {
		pointer = bold("›")
	}
	return pointer + b.looks.paint(row{text: b.text(l, true, t), state: state}, width)
}

// entryAt is the worker drawn at y, if there's one.
func (b *browser) entryAt(y int) *entry {
	all := b.lines(b.shown(), b.table())
	if n := b.top + y - b.headRows(); y >= b.headRows() && y < b.headRows()+b.height() && n < len(all) {
		return all[n].entry
	}
	return nil
}

func (b *browser) draw() []string {
	shown := b.shown()
	t := b.table()
	all := b.lines(shown, t)
	// The selected worker's lines, with the padding around them when there's room.
	from, to := -1, -1
	state := plain
	if len(shown) > 0 {
		selected := shown[b.at(shown)]
		state = selected.state
		from = slices.IndexFunc(all, func(l listed) bool { return l.entry == selected })
		to = from + 1
		if t.summary == 0 {
			to++
		}
		if b.roomy() {
			from, to = from-1, to+1
		}
		b.top = max(min(b.top, from), to-b.height())
	}
	b.top = max(0, min(b.top, len(all)-b.height()))
	b.loaders = b.loaders[:0]
	drawn := []string{bold("    " + t.row("Worker", "Status", "Model", "Folder", "Summary", "Took", "Ended"))}
	if b.roomy() {
		rule := "  " + dim(strings.Repeat("─", max(0, b.columns-4)))
		drawn = []string{"  " + bold("hench"), "", drawn[0], rule}
	}
	for n := range b.height() {
		text := ""
		if at := b.top + n; at < len(all) {
			line, back := all[at], plain
			if at >= from && at < to {
				back = state
				text = b.card(line, at == from, state, t)
			} else if line.entry != nil {
				text = " " + b.text(line, false, t)
			}
			if line.entry != nil && !line.second && line.entry.state == running {
				b.loaders = append(b.loaders, loader{2, len(drawn), back})
			}
		} else if len(shown) == 0 && n == len(all) {
			text = dim("    None match.")
			if len(b.entries) == 0 {
				text = dim("    No workers.")
			}
		}
		drawn = append(drawn, text)
	}
	drawn = append(drawn, b.footer(len(shown))...)
	for n, line := range drawn {
		drawn[n] = ansi.Truncate(line, b.columns, "")
	}
	return drawn
}

// footer is a bar like a transcript's: the filter or how to have one, and the keys.
func (b *browser) footer(shown int) []string {
	left, right := "  "+dim("Type to filter"), "Enter open · q quit"
	if b.filter != "" {
		left = "  Filter: " + bold(b.filter) + "▏" + dim(fmt.Sprintf(" %d of %d", shown, len(b.entries)))
		right = "Enter open · Esc clear"
	}
	if space := b.columns - ansi.StringWidth(left) - ansi.StringWidth(right) - 2; space > 0 {
		left += strings.Repeat(" ", space) + dim(right)
	}
	bar := func(text string) string {
		return b.looks.paint(row{text: ansi.Truncate(text, b.columns, "…"), state: stopped}, b.columns)
	}
	if !b.roomy() {
		return []string{bar(left)}
	}
	return []string{"", bar(""), bar(left)}
}

func (b *browser) View() tea.View {
	if b.drawn == nil {
		v := tea.NewView(strings.Join(b.draw(), "\n"))
		v.AltScreen, v.MouseMode, v.WindowTitle = true, tea.MouseModeCellMotion, "hench"
		b.drawn = &v
	}
	return *b.drawn
}

type browseCmd struct{}

func (browseCmd) Run(c *config) error {
	if !onTerminal() {
		return errors.New("browse needs a terminal; hench list prints the workers")
	}
	if err := c.pruneHistory(); err != nil {
		return err
	}
	b := newBrowser(c.View)
	for {
		b.chosen = nil
		if err := b.load(); err != nil { // So that the first drawing has them.
			return err
		}
		if _, err := tea.NewProgram(b).Run(); err != nil && !errors.Is(err, tea.ErrInterrupted) {
			return err
		}
		if b.err != nil || b.chosen == nil {
			return b.err
		}
		w := b.chosen.worker
		title := header(w, w.Turn)
		if b.chosen.deleted {
			title += dim(" · deleted")
		}
		m := newModel(newFollower(w, 1, w.Turn), title, c)
		m.screen.back = true
		m.closing = true // Rex would bring back the transcript without the list.
		if err := m.run(); err != nil {
			return err
		}
	}
}

func onTerminal() bool { return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) }
