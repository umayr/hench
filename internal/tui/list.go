package tui

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// entry is a worker in the list.
type entry struct {
	worker  *worker.Worker
	state   transcript.State
	took    time.Duration
	when    time.Time // When its turn ended or, while it runs, started.
	about   string
	since   string // For how long it has been doing that, when that's a while.
	task    string // The first line of its brief, while it runs.
	deleted bool

	model, folder string
	tokens        int64
	spent         []spent
}

// spent is what a turn used, and when it ended.
type spent struct {
	when time.Time
	acp.Usage
}

// over says whether the entry stays as it is until the worker's next turn.
func (e *entry) over() bool { return disk.IsFile(e.worker.Files(e.worker.Turn).Result) }

func newEntry(w *worker.Worker, deleted bool) (*entry, error) {
	r, err := w.Status(w.Turn)
	if err != nil {
		return nil, err
	}
	files := w.Files(w.Turn)
	e := &entry{
		worker: w, state: outcome(r), took: time.Duration(r.DurationMS) * time.Millisecond,
		about: firstLine(r.Report), deleted: deleted,
	}
	e.model, e.folder = place(w)
	for n := 1; n <= w.Turn; n++ {
		file := w.Files(n).Result
		var each worker.Result
		if info, err := os.Stat(file); err == nil && disk.ReadJSON(file, &each) == nil && each.Usage != nil {
			e.spent = append(e.spent, spent{when: info.ModTime(), Usage: *each.Usage})
			e.tokens += each.Usage.Input + each.Usage.Output
		}
	}
	stamps := []string{files.Result, files.Log, files.Brief}
	switch e.state {
	case transcript.Running:
		brief, _ := os.ReadFile(files.Brief)
		e.task, stamps = firstLine(string(brief)), stamps[2:]
		e.about = e.task
	case transcript.Asking:
		e.about = firstLine(r.Question)
	case transcript.Failed:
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

// follow says what a running worker is doing, once it does something.
func (e *entry) follow(s *transcript.Watch) {
	s.Read()
	since := func(at int64) time.Duration {
		if at == 0 {
			return 0
		}
		return time.Since(time.UnixMilli(at))
	}
	if call := s.Transcript.Current(); call != nil {
		e.about = painter{cwd: e.worker.Cwd}.step(call, aLine)
		if _, command, found := strings.Cut(e.about, ": $ "); found && !strings.Contains(toolName(call.Name), ":") {
			e.about = "$ " + command // That it's a shell goes without saying.
		}
		if d := since(s.Began[call]); d >= time.Minute {
			e.since = "for " + rough(d)
		}
	} else if text := firstLine(s.Transcript.LastMessage()); text != "" {
		e.about = text
		if d := since(s.Last); d >= time.Minute {
			e.since = "quiet for " + rough(d)
		}
	}
}

func (e *entry) status() string {
	switch {
	case e.state == transcript.Asking && e.deleted:
		return "asked" // Nobody can answer it now.
	case e.state == transcript.Asking:
		return "needs answer"
	case e.state == transcript.Running:
		return "running"
	case e.state == transcript.Failed:
		return "failed"
	case e.state == transcript.Stopped:
		return "stopped"
	}
	return "finished"
}

// rank puts what needs someone first, and what's deleted last.
func (e *entry) rank() int {
	switch {
	case e.deleted:
		return 3
	case e.state == transcript.Asking:
		return 0
	case e.state == transcript.Running:
		return 1
	}
	return 2
}

// place is what a worker runs on, without Pi's provider, and the name of the folder it's in.
// A worktree, mostly by the worker's name, is just the repository.
func place(w *worker.Worker) (model, folder string) {
	model = w.Model[strings.LastIndexByte(w.Model, '/')+1:]
	if model == "" {
		model = w.Agent
	}
	folder, _, _ = strings.Cut(w.Cwd, "/.worktree/")
	if home, _ := os.UserHomeDir(); folder == home {
		return clean(model), "~"
	}
	return clean(model), clean(filepath.Base(folder))
}

// has says whether every word of a filter is somewhere in the entry.
func (e *entry) has(filter string) bool {
	if filter == "" {
		return true
	}
	texts := []string{e.worker.Name, e.worker.Agent, e.worker.Model, e.worker.Effort, e.worker.Cwd, e.status(), e.about, e.task}
	if e.deleted {
		texts = append(texts, "deleted")
	}
	all := strings.ToLower(strings.Join(texts, " "))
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
	config        *config.Config
	looks         looks
	columns, rows int
	entries       []*entry
	history       []*entry
	historyAt     time.Time                    // The history as of when.
	today         acp.Usage                    // What the turns that ended today used.
	watches       map[string]*transcript.Watch // What the running workers do, by their folder.
	filter        string
	selected      string // The folder of the selected worker.
	top           int
	pressed       int
	chosen        *entry
	reply         bool   // The chosen one is to be sent a message.
	found         *hit   // What was searched for in it.
	confirm       *entry // The one to stop or delete, once that's confirmed.
	stops         bool   // Which of the two was asked.
	note          string
	help          bool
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

func newBrowser(c *config.Config) *browser {
	return &browser{
		config: c, looks: looksOf(c.View), columns: 80, rows: 24, pressed: -1,
		spin: time.Duration(c.View.SpinnerMS) * time.Millisecond,
	}
}

// load reads the workers. The history only changes when its folder does.
func (b *browser) load() error {
	was := b.at(b.shown())
	known := map[string]*entry{}
	for _, e := range b.entries {
		known[e.worker.Dir] = e
	}
	read := func(dir string, deleted bool) ([]*entry, error) {
		all, err := worker.AllIn(dir)
		var entries []*entry
		for _, w := range all {
			if e := known[w.Dir]; e != nil && e.state != transcript.Running && e.worker.Turn == w.Turn && e.over() {
				entries = append(entries, e)
				continue
			}
			e, failed := newEntry(w, deleted)
			if failed != nil {
				return nil, failed
			}
			entries = append(entries, e)
		}
		return entries, err
	}
	if info, err := os.Stat(worker.HistoryRoot()); err != nil {
		b.history, b.historyAt = nil, time.Time{}
	} else if !info.ModTime().Equal(b.historyAt) {
		if b.history, err = read(worker.HistoryRoot(), true); err != nil {
			return err
		}
		b.historyAt = info.ModTime()
	}
	live, err := read(worker.Root(), false)
	if err != nil {
		return err
	}
	b.entries = append(live, b.history...)
	slices.SortStableFunc(b.entries, func(x, y *entry) int {
		return cmp.Or(x.rank()-y.rank(), y.when.Compare(x.when))
	})
	b.follow(live)
	year, month, day := time.Now().Date()
	midnight := time.Date(year, month, day, 0, 0, 0, 0, time.Local)
	b.today = acp.Usage{}
	for _, e := range b.entries {
		for _, s := range e.spent {
			if !s.when.Before(midnight) {
				b.today.Add(s.Input, s.Cached, s.Output)
			}
		}
	}
	// When the selected worker is gone, the one that took its place is selected.
	shown := b.shown()
	if b.selected != "" && len(shown) > 0 && shown[b.at(shown)].worker.Dir != b.selected {
		b.selected = shown[min(was, len(shown)-1)].worker.Dir
	}
	return nil
}

// follow reads what's new in the logs of the workers that run.
func (b *browser) follow(live []*entry) {
	watches := map[string]*transcript.Watch{}
	for _, e := range live {
		if e.state != transcript.Running {
			continue
		}
		path := e.worker.Files(e.worker.Turn).Log
		if watches[path] = b.watches[path]; watches[path] == nil {
			watches[path] = transcript.NewWatch(e.worker)
		}
		e.follow(watches[path])
	}
	for path, s := range b.watches {
		if watches[path] == nil {
			s.Log.Close()
		}
	}
	b.watches = watches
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
	return slices.ContainsFunc(b.entries, func(e *entry) bool { return e.state == transcript.Running })
}

// at is where the selected worker is among those shown, or the first when it isn't.
func (b *browser) at(shown []*entry) int {
	return max(0, slices.IndexFunc(shown, func(e *entry) bool { return e.worker.Dir == b.selected }))
}

func (b *browser) selectBy(step int) {
	if shown := b.shown(); len(shown) > 0 {
		b.selected = shown[max(0, min(len(shown)-1, b.at(shown)+step))].worker.Dir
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
	case noteMsg:
		b.note = string(msg)
		b.err = b.load() // It may be that a worker ended or went.
	case pickedMsg:
		at := slices.IndexFunc(b.entries, func(e *entry) bool { return inState(e.worker) == msg.dir })
		if at >= 0 {
			b.found = &msg.hit
			return b.open(b.entries[at])
		}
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
		return b, tea.Batch(tea.Raw(listLoaders{browser: b}), after(b.spin, spinMsg{}))
	case tea.WindowSizeMsg:
		b.columns, b.rows = msg.Width, msg.Height
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			b.selectBy(-1)
		} else if msg.Button == tea.MouseWheelDown {
			b.selectBy(1)
		}
	case tea.MouseClickMsg:
		// A click elsewhere is no yes, and there's nothing to open behind the help.
		b.pressed, b.note = -1, ""
		if b.confirm != nil || b.help {
			b.confirm, b.help = nil, false
		} else if msg.Button == tea.MouseLeft {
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
	b.note = ""
	name := msg.String()
	if e := b.confirm; e != nil {
		b.confirm = nil
		if name == "y" {
			return b, b.end(e)
		}
		return b, nil
	}
	if b.help {
		b.help = false
		if name == "?" || name == "esc" {
			return b, nil
		}
	}
	var on *entry
	if shown := b.shown(); len(shown) > 0 {
		on = shown[b.at(shown)]
	}
	switch {
	case name == "?" && b.filter == "":
		b.help = true
	case name == "ctrl+f":
		var all []*worker.Worker
		for _, e := range b.entries {
			all = append(all, e.worker)
		}
		return b, searchAll(b.config.Tools, all)
	case name == "ctrl+r" && on != nil:
		b.reply = true
		return b.open(on)
	case name == "ctrl+x" && on != nil:
		b.confirm, b.stops = on, on.runs()
	case name == "ctrl+d" && on != nil:
		return b, openGit(b.config.Tools, on.worker)
	case name == "ctrl+y" && on != nil:
		return b, copyCmd(b.report(on))
	case name == "ctrl+c", b.filter == "" && (name == "q" || name == "esc"):
		return b, tea.Quit
	case name == "esc", name == "ctrl+u":
		b.filter = ""
	case name == "enter":
		return b.open(on)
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

// report is a worker's last message, or what a running one said last.
func (b *browser) report(e *entry) string {
	if s := b.watches[e.worker.Files(e.worker.Turn).Log]; s != nil {
		return s.Transcript.LastMessage()
	}
	r, _ := e.worker.Status(e.worker.Turn)
	return r.Text()
}

// runs says whether something of the worker is left to stop.
func (e *entry) runs() bool {
	busy, _ := e.worker.Busy()
	return !e.deleted && busy
}

// end stops or deletes a worker, whichever was asked. It may have ended, or have been
// resumed, since then.
func (b *browser) end(e *entry) tea.Cmd {
	name, stops := e.worker.Name, b.stops
	b.note = "Deleting " + name + "…"
	if stops {
		b.note = "Stopping " + name + "…"
	}
	do := func() error {
		if e.deleted {
			return os.RemoveAll(e.worker.Dir)
		}
		w, err := worker.Read(e.worker.Dir)
		if err != nil {
			return err
		}
		if stops {
			_, err = w.Interrupt()
			return err
		}
		if err := w.Idle(); err != nil {
			return err
		}
		// As hench rm does, it keeps work that's nowhere else.
		if err := worker.CheckUnsaved([]*worker.Worker{w}, false); err != nil {
			return err
		}
		return w.Delete(b.config, false)
	}
	return func() tea.Msg {
		if err := do(); err != nil {
			return noteMsg(err.Error())
		} else if stops {
			return noteMsg("Stopped " + name + ".")
		}
		return noteMsg("Deleted " + name + ".")
	}
}

// question asks before a worker is stopped or deleted.
func (b *browser) question(e *entry) string {
	name := e.worker.Name
	switch {
	case e.deleted:
		return "Delete " + name + "'s transcript for good?"
	case b.stops:
		return "Stop " + name + "?"
	}
	what := name
	if !e.worker.WorktreeGone() {
		what += " and its worktree"
	}
	if b.config.History != "" {
		return "Delete " + what + "? Its transcript stays for " + b.config.History + "."
	}
	return "Delete " + what + ", with its transcript?"
}

func (b *browser) open(e *entry) (tea.Model, tea.Cmd) {
	if e == nil {
		return b, nil
	}
	b.chosen, b.selected = e, e.worker.Dir
	return b, tea.Quit
}

// listed is a line of the list: the first or second of a worker, a heading, or empty.
type listed struct {
	entry   *entry
	second  bool
	heading string
}

// table is how wide each column is. One that isn't shown has no width: a pane that's too
// narrow for the summary has it on a second line.
type table struct{ name, status, model, effort, folder, tokens, took, ended, summary int }

const (
	gap        = "   "
	leastAbout = 40
	leastPlace = len("Folder")
	leastName  = 12
)

// table fits the columns to all the workers, so that a filter doesn't move them.
func (b *browser) table() table {
	t := table{name: len("Worker"), status: len("finished"), model: len("Model"), folder: len("Folder"), took: len("Took"), ended: len("59m ago")}
	for _, e := range b.entries {
		took := e.took
		if e.state == transcript.Running {
			took = time.Since(e.when)
		}
		if took >= 10*time.Hour {
			t.took = len("10h 59m")
		} else if took >= time.Hour {
			t.took = max(t.took, len("1h 59m"))
		}
		if e.tokens > 0 {
			t.tokens = len("Tokens")
		}
		t.name = min(24, max(t.name, ansi.StringWidth(e.worker.Name)))
		t.status = max(t.status, len(e.status()))
		t.model = min(24, max(t.model, ansi.StringWidth(e.model)))
		if e.worker.Effort != "" {
			t.effort = min(12, max(t.effort, len("Effort"), ansi.StringWidth(clean(e.worker.Effort))))
		}
		t.folder = min(24, max(t.folder, ansi.StringWidth(e.folder)))
	}
	// The mark is before them and a margin after.
	rest := b.columns - 4 - 2 - (t.name + t.status + t.model + t.folder + t.took + t.ended + 5*len(gap))
	if t.effort > 0 {
		rest -= t.effort + len(gap)
	}
	if tokens := t.tokens; tokens > 0 {
		// They are the first to go, unless the summary has to anyway.
		without := rest - len(gap)
		if rest -= tokens + len(gap); rest < 0 || rest-len(gap) < leastAbout && without >= leastAbout {
			rest, t.tokens = rest+tokens+len(gap), 0
		}
	}
	if rest-len(gap) >= leastAbout {
		t.summary = rest - len(gap)
		return t
	}
	enough := min(t.name, leastName)
	t.folder += rest
	if t.folder < leastPlace {
		t.folder, t.took = t.folder+t.took+len(gap), 0
	}
	if t.folder < leastPlace && t.effort > 0 {
		t.folder, t.effort = t.folder+t.effort+len(gap), 0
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

// row puts text in the columns. The numbers are on the right of theirs, and the summary
// comes last: before them, a short one would leave them far from the rest.
func (t table) row(name, status, model, effort, folder, tokens, took, ended, summary string) string {
	var cells []string
	for _, cell := range []struct {
		text  string
		width int
		right bool
	}{
		{name, t.name, false}, {status, t.status, false}, {model, t.model, false},
		{effort, t.effort, false}, {folder, t.folder, false},
		{tokens, t.tokens, true}, {took, t.took, true}, {ended, t.ended, true},
		{summary, t.summary, false},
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
	deleted := slices.IndexFunc(shown, func(e *entry) bool { return e.deleted })
	for n, e := range shown {
		if n == deleted {
			all = append(all, listed{heading: fmt.Sprintf("Deleted (%d)", len(shown)-n)})
			if b.roomy() {
				all = append(all, listed{})
			}
		}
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
	if e == nil && l.heading != "" {
		return "   " + bold(l.heading)
	} else if e == nil {
		return ""
	}
	summary, width := e.about, t.summary
	if l.second {
		width = b.columns - 6
	}
	if e.since != "" { // That stays however long the rest is.
		summary = cut(summary, width-len(e.since)-3) + " · " + e.since
	}
	if !selected {
		summary = dim(summary)
	}
	if l.second {
		return "   " + cut(summary, width)
	}
	name, tokens := clean(e.worker.Name), "–"
	if !e.deleted || selected {
		name = bold(name)
	}
	if e.tokens > 0 {
		tokens = count(e.tokens)
	}
	took, ended := e.took, rough(time.Since(e.when))+" ago"
	if e.state == transcript.Running {
		took, ended = time.Since(e.when), "–"
	}
	look := b.looks[e.state]
	status := dim(e.status())
	if !e.deleted && (e.state == transcript.Asking || e.state == transcript.Running || e.state == transcript.Failed) {
		status = look.paint(e.status())
	}
	mark := look.mark
	if e.state == transcript.Running {
		mark = spinner[b.frame%len(spinner)]
	}
	return " " + look.paint(mark) + " " +
		t.row(name, status, dim(e.model), dim(clean(e.worker.Effort)), dim(e.folder), dim(tokens), dim(minutes(took)), dim(ended), summary)
}

// card is a line of the selected worker, a column in from both sides. The padding is half
// a row, so that it doesn't touch the workers above and below.
func (b *browser) card(l listed, first bool, state transcript.State, t table) string {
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
	state := transcript.Plain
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
		if selected == shown[0] && to <= b.height() {
			b.top = 0 // With the heading above it.
		}
	}
	b.top = max(0, min(b.top, len(all)-b.height()))
	b.loaders = b.loaders[:0]
	drawn := []string{bold("    " + t.row("Worker", "Status", "Model", "Effort", "Folder", "Tokens", "Took", "Ended", "Summary"))}
	if b.roomy() {
		rule := "  " + dim(strings.Repeat("─", max(0, b.columns-4)))
		title := "  " + bold("hench")
		if b.today.Input > 0 {
			today := "Today: " + b.today.String()
			title += strings.Repeat(" ", max(2, b.columns-9-len(today))) + dim(today)
		}
		drawn = []string{title, "", drawn[0], rule}
	}
	if b.help {
		drawn = append(drawn, b.helpRows()...)
	}
	for n := 0; n < b.height() && !b.help; n++ {
		text := ""
		if at := b.top + n; at < len(all) {
			line, back := all[at], transcript.Plain
			if at >= from && at < to {
				back = state
				text = b.card(line, at == from, state, t)
			} else if line.entry != nil || line.heading != "" {
				text = " " + b.text(line, false, t)
			}
			if line.entry != nil && !line.second && line.entry.state == transcript.Running {
				b.loaders = append(b.loaders, loader{x: 2, y: len(drawn), state: back})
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

var listHelp = [][2]string{
	{"type", "filter"},
	{"Enter, click", "open the transcript"},
	{"↑ ↓", "select"},
	{"Ctrl+F", "search all transcripts"},
	{"Ctrl+R", "reply, once its turn is over"},
	{"Ctrl+Y", "copy its last message"},
	{"Ctrl+D", "open its folder in lazygit or tig"},
	{"Ctrl+X", "stop it, or delete it once it ended"},
	{"q, Esc", "close the list"},
}

// helpRows are the keys, in place of the workers.
func (b *browser) helpRows() []string {
	rows := make([]string, b.height())
	at := 0
	if b.roomy() {
		at = 1
	}
	for _, line := range listHelp {
		if at < len(rows) {
			rows[at] = "    " + bold(line[0]+strings.Repeat(" ", 18-ansi.StringWidth(line[0]))) + dim(line[1])
			at++
		}
	}
	return rows
}

// footer is a bar like a transcript's: the filter or how to have one, and the keys.
func (b *browser) footer(shown int) []string {
	left, right := "  "+dim("Type to filter"), "Enter open · ? help · q quit"
	if b.filter != "" {
		left = "  Filter: " + bold(b.filter) + "▏" + dim(fmt.Sprintf(" %d of %d", shown, len(b.entries)))
		right = "Enter open · Esc clear"
	}
	if b.confirm != nil {
		left, right = "  "+bold(b.question(b.confirm)), "y yes · any other key no"
	} else if b.note != "" {
		left, right = "  "+bold(oneLine(b.note, 300)), "? help"
	} else if b.help {
		right = "? close help"
	}
	if space := b.columns - ansi.StringWidth(left) - ansi.StringWidth(right) - 2; space > 0 {
		left += strings.Repeat(" ", space) + dim(right)
	}
	bar := func(text string) string {
		return b.looks.paint(row{text: ansi.Truncate(text, b.columns, "…"), state: transcript.Stopped}, b.columns)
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

// Browse shows the list of workers, and the transcript of each that is chosen, until it's closed.
func Browse(c *config.Config) error {
	if !OnTerminal() {
		return errors.New("browse needs a terminal; hench list prints the workers")
	}
	if err := worker.PruneHistory(c); err != nil {
		return err
	}
	b := newBrowser(c)
	for {
		b.chosen, b.found, b.reply = nil, nil, false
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
		m := newModel(transcript.NewFollower(w, 1, w.Turn), title, c)
		m.screen.back = true
		m.closing = true // Rex would bring back the transcript without the list.
		m.screen.columns, m.screen.rows = b.columns, b.rows
		if b.found != nil || b.reply {
			if _, err := m.follower.Poll(); err != nil {
				return err
			}
		}
		if b.found != nil {
			m.screen.show(*b.found)
		}
		if b.reply {
			m.startReply()
		}
		if err := m.run(); err != nil {
			return err
		}
	}
}
