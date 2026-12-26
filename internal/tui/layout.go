package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// What a pane shows. A message and the calls after it are one step: closed, one line
// with the tools and the message; open, the whole message and its calls, with their
// commands and output. screen.go puts these rows on the screen.

func style(on, off, text string) string { return "\x1b[" + on + "m" + text + "\x1b[" + off + "m" }
func bold(text string) string           { return style("1", "22", text) }
func dim(text string) string            { return style("2", "22", text) }
func red(text string) string            { return style("31", "39", text) }
func green(text string) string          { return style("32", "39", text) }
func yellow(text string) string         { return style("33", "39", text) }

var controls = regexp.MustCompile("[\x00-\x09\x0b-\x1f\x7f\u0080-\u009f]")

// clean leaves only text. A worker can quote anything, so no escape sequence or other
// control character (a carriage return, say) reaches the terminal.
func clean(text string) string {
	text = ansi.Strip(strings.ToValidUTF8(text, "\ufffd"))
	return controls.ReplaceAllString(strings.ReplaceAll(text, "\t", "  "), "")
}

// chop splits plain text into pieces no wider than width columns.
func chop(text string, width int) []string {
	return strings.Split(ansi.Hardwrap(text, max(width, 1), true), "\n")
}

func cut(text string, width int) string { return ansi.Truncate(text, max(width, 1), "…") }

// wrap breaks text at spaces to fit width, and longer words anywhere.
func wrap(text string, width int) []string {
	var lines []string
	line, used := "", 0
	for word := range strings.SplitSeq(text, " ") {
		size := ansi.StringWidth(word)
		if used > 0 && used+1+size > width {
			lines = append(lines, line)
			line, used = "", 0
		} else if line != "" || used > 0 {
			line += " "
			used++
		}
		line += word
		used += size
		if size > width {
			pieces := chop(line, width)
			lines = append(lines, pieces[:len(pieces)-1]...)
			line = pieces[len(pieces)-1]
			used = ansi.StringWidth(line)
		}
	}
	return append(lines, line)
}

var sgr = regexp.MustCompile(`\x1b\[(\d+)m`)

// selfContained closes a style left open by one row there and reopens it on the
// next, since each row is drawn on its own.
func selfContained(rows []string) []string {
	var weight, colour string
	for i, row := range rows {
		start := weight + colour
		for _, code := range sgr.FindAllStringSubmatch(row, -1) {
			switch code[1] {
			case "22":
				weight = ""
			case "39":
				colour = ""
			case "1", "2":
				weight = code[0]
			default:
				colour = code[0]
			}
		}
		rows[i] = start + row
		if weight+colour != "" {
			rows[i] += "\x1b[0m"
		}
	}
	return rows
}

var (
	codeSpan  = regexp.MustCompile("`([^`]+)`")
	strong    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	heading   = regexp.MustCompile(`^#+\s+(.*)`)
	listStart = regexp.MustCompile(`^(\s*)((?:[-*]|\d+\.)\s+)?(.*)$`)
)

// inline styles code and bold text. Stars inside code are held aside so that
// `**/*.go` isn't read as bold.
func inline(text string) string {
	const star = "\ue000"
	text = codeSpan.ReplaceAllStringFunc(text, func(span string) string {
		return yellow(strings.ReplaceAll(strings.Trim(span, "`"), "*", star))
	})
	text = strong.ReplaceAllString(text, bold("$1"))
	return strings.ReplaceAll(text, star, "*")
}

func markdown(text string, width int) []string {
	fenced := false
	var rows []string
	for line := range strings.SplitSeq(strings.TrimSpace(clean(text)), "\n") {
		switch trimmed := strings.TrimSpace(line); {
		case strings.HasPrefix(trimmed, "```"):
			fenced = !fenced
		case fenced:
			for _, part := range chop(line, width-2) {
				rows = append(rows, dim("  "+part))
			}
		case strings.HasPrefix(trimmed, "|"):
			rows = append(rows, chop(line, width)...)
		case heading.MatchString(line):
			for _, part := range wrap(inline(heading.FindStringSubmatch(line)[1]), width) {
				rows = append(rows, bold(part))
			}
		default:
			parts := listStart.FindStringSubmatch(line)
			bullet := parts[2]
			if strings.HasPrefix(bullet, "-") || strings.HasPrefix(bullet, "*") {
				bullet = "•" + bullet[1:]
			}
			start := parts[1] + bullet
			hang := strings.Repeat(" ", ansi.StringWidth(start))
			for i, part := range wrap(inline(parts[3]), width-len(hang)) {
				if i == 0 {
					part = start + part
				} else {
					part = hang + part
				}
				rows = append(rows, part)
			}
		}
	}
	return selfContained(rows)
}

// shortTime is a duration to the second, as `1m 30s`, or from an hour on to the minute.
func shortTime(d time.Duration) string {
	seconds := int(d.Round(time.Second).Seconds())
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	} else if seconds >= 3600 {
		return fmt.Sprintf("%dh %dm", seconds/3600, seconds/60%60)
	}
	return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
}

// look is how a state shows: its mark, the colour of the mark and name, the background
// of its rows and the text on it.
type look struct {
	mark, fore, back, text string
}

type looks map[transcript.State]look

// The default colours' backgrounds on the default one, tuned by eye.
var backs = map[string][3]int{
	"#bd93f9": {51, 45, 70}, "#50fa7b": {34, 56, 44}, "#ff5555": {58, 34, 40}, "#ffb86c": {58, 46, 34},
}

// rgb reads a colour that the settings were checked to have as #rrggbb.
func rgb(colour string) [3]int {
	value, _ := strconv.ParseInt(strings.TrimPrefix(colour, "#"), 16, 32)
	return [3]int{int(value >> 16), int(value >> 8 & 255), int(value & 255)}
}

func looksOf(v config.View) looks {
	code := func(c [3]int) string { return fmt.Sprintf("2;%d;%d;%d", c[0], c[1], c[2]) }
	backdrop, text := rgb(v.Background), "38;"+code(rgb(v.Text))
	tinted := func(mark, colour string) look {
		own := rgb(colour)
		var back [3]int
		for i := range own {
			back[i] = backdrop[i] + (own[i]-backdrop[i])*12/100
		}
		if tuned, found := backs[colour]; found && v.Background == config.DefaultBackground {
			back = tuned
		}
		return look{mark: mark, fore: "38;" + code(own), back: "48;" + code(back), text: text}
	}
	return looks{
		transcript.Running:   tinted("●", v.Running),
		transcript.Succeeded: tinted("✓", v.OK),
		transcript.Failed:    tinted("✗", v.Failed),
		transcript.Mixed:     tinted("!", v.Mixed),
		transcript.Asking:    tinted("?", v.Mixed),
		transcript.Stopped:   {mark: "■", fore: "2", back: "48;" + code(backdrop), text: text},
	}
}

func (l look) paint(text string) string {
	if l.fore == "2" {
		return dim(text)
	}
	return style(l.fore, "39", text)
}

// row is one line of the view. A click on it opens item.
type row struct {
	text  string
	item  *transcript.Item
	state transcript.State
	first bool // The line of its item that can be selected.
}

// paint is a row ready to print, on the background of its state if it has one. It
// fills width columns, or the whole line when width is 0.
func (l looks) paint(r row, width int) string {
	if r.state == transcript.Plain {
		return r.text
	}
	// The background is the same in any theme, so the text on it is too.
	fore := l[r.state].text
	base := "\x1b[0;" + fore + ";" + l[r.state].back + "m"
	text := strings.ReplaceAll(r.text, "\x1b[39m", "\x1b["+fore+"m")
	text = strings.ReplaceAll(text, "\x1b[0m", base)
	fill := "\x1b[K"
	if width > 0 {
		fill = strings.Repeat(" ", max(0, width-ansi.StringWidth(text)))
	}
	return base + text + fill + "\x1b[0m"
}

// painter turns items into rows for one folder and width.
type painter struct {
	looks looks
	cwd   string
	width int
}

func toolName(name string) string {
	name = clean(name)
	if rest, found := strings.CutPrefix(name, "mcp__"); found {
		return strings.Replace(rest, "__", " ", 1)
	}
	return name
}

// short leaves out the worker's folder and the home folder.
func (p painter) short(text string) string {
	home, _ := os.UserHomeDir()
	text = strings.ReplaceAll(clean(text), p.cwd+"/", "")
	return strings.ReplaceAll(strings.ReplaceAll(text, p.cwd, "."), home, "~")
}

var (
	spaces   = regexp.MustCompile(`\s+`)
	newlines = regexp.MustCompile(`\s*\n\s*`)
	cdHere   = regexp.MustCompile(`^cd \.\s*(&&|;|\n)\s*`)
	exitLine = regexp.MustCompile(`^Exit code (\d+)$`)
)

func (p painter) failure(call *transcript.Item) string {
	if call.Outlived {
		return "failed in the background"
	}
	var lines []string
	for line := range strings.SplitSeq(call.Result(), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	code := ""
	if call.Terminal != nil && call.Terminal.Exit != nil && call.Terminal.Exit.ExitCode != nil {
		code = strconv.Itoa(*call.Terminal.Exit.ExitCode)
	}
	if len(lines) > 0 {
		if found := exitLine.FindStringSubmatch(lines[0]); found != nil {
			code, lines = found[1], lines[1:]
		}
	}
	parts := []string{"failed"}
	if code != "" {
		parts = append(parts, "exit "+code)
	}
	if len(lines) > 0 {
		// A failed command's last line usually holds the error; others say it first.
		why := lines[0]
		if code != "" {
			why = lines[len(lines)-1]
		}
		parts = append(parts, why)
	}
	return p.short(strings.Join(parts, " · "))
}

// about says what a call does, in one line.
func (p painter) about(call *transcript.Item) string {
	for _, key := range []string{"description", "file_path", "pattern", "query"} {
		if text := call.InputText(key); text != "" {
			return spaces.ReplaceAllString(p.short(text), " ")
		}
	}
	if command := call.Command(); command != "" {
		command = cdHere.ReplaceAllString(strings.TrimSpace(p.short(command)), "")
		return "$ " + spaces.ReplaceAllString(newlines.ReplaceAllString(command, " ↵ "), " ")
	}
	if call.Title != call.Name {
		return spaces.ReplaceAllString(p.short(call.Title), " ")
	}
	return ""
}

func (p painter) callRows(call *transcript.Item, indent string) []string {
	name, about, state := toolName(call.Name), p.about(call), call.State()
	colour := dim
	if state == transcript.Failed {
		// Why comes before what, since only one line is certain to show.
		about = strings.TrimSuffix(p.failure(call)+" · "+about, " · ")
		colour = red
	}
	look := p.looks[state]
	rest := cut(about, p.width-len(indent)-ansi.StringWidth(name)-3)
	rows := []string{indent + look.paint(look.mark+" "+name) + " " + colour(rest)}
	if call.Open {
		rows = append(rows, p.detail(call, indent)...)
	}
	return rows
}

// detail is a call's whole input and output.
func (p painter) detail(call *transcript.Item, indent string) []string {
	var rows []string
	body := func(text string, colour func(string) string) {
		for line := range strings.SplitSeq(strings.TrimRight(clean(text), "\n"), "\n") {
			for _, part := range chop(line, p.width-len(indent)-4) {
				if colour != nil {
					part = colour(part)
				}
				rows = append(rows, indent+"  "+dim("│")+" "+part)
			}
		}
	}
	_, isEdit := call.Input["old_string"]
	_, isWrite := call.Input["content"]
	switch {
	case call.Command() != "":
		body(call.Command(), yellow)
	case isEdit:
		body(call.InputText("old_string"), red)
		body(call.InputText("new_string"), green)
	case isWrite:
		body(call.InputText("content"), green)
	case call.Before+call.After != "":
		if call.Before != "" {
			body(call.Before, red)
		}
		body(call.After, green)
	case len(call.Input) > 0:
		data, _ := json.MarshalIndent(call.Input, "", "  ")
		body(string(data), yellow)
	default:
		body(call.Title, yellow)
	}
	rows = append(rows, indent+"  "+dim("├─"))
	output := strings.TrimSpace(call.Result())
	switch {
	case output != "":
		body(call.Result(), nil)
	case call.Answered:
		body("(no output)", nil)
	case call.State() == transcript.Running:
		body("(still running)", nil)
	default:
		body("(no result)", nil)
	}
	return rows
}

// tally names the tools a step used, as `Bash ×2 + Edit`.
func tally(calls []*transcript.Item) string {
	var names []string
	count := map[string]int{}
	for _, call := range calls {
		name := toolName(call.Name)
		if count[name] == 0 {
			names = append(names, name)
		}
		count[name]++
	}
	more := ""
	if len(names) > 3 {
		more = fmt.Sprintf(" + %d more", len(names)-2)
		names = names[:2]
	}
	for i, name := range names {
		if count[name] > 1 {
			names[i] = fmt.Sprintf("%s ×%d", name, count[name])
		}
	}
	return strings.Join(names, " + ") + more
}

func (p painter) stepRows(step *transcript.Item) []row {
	itsState := step.State()
	look := p.looks[itsState]
	// The arrow and the counts tell a step of several calls from a single call.
	several := len(step.Calls) > 1
	tools := tally(step.Calls) + ":"
	if several && step.Open {
		tools = "▼ " + tools
	} else if several {
		tools = "▶ " + tools
	}
	start := ansi.StringWidth(tools) + 5
	limit := p.width - start - 2
	if step.Open {
		limit = min(limit, 110)
	}
	lines := markdown(step.Text, max(10, limit))
	if !step.Open && len(lines) > 1 {
		lines = []string{lines[0] + dim(" …")}
	}
	var rows []row
	add := func(text string) { rows = append(rows, row{text: text, item: step, state: itsState}) }
	for i, line := range lines {
		if i == 0 {
			add("  " + look.paint(look.mark+" "+tools) + " " + line)
		} else {
			add(strings.Repeat(" ", start) + line)
		}
	}
	rows[0].first = true
	const nested = "    "
	switch {
	case several && step.Open:
		for _, call := range step.Calls {
			for i, text := range p.callRows(call, nested) {
				rows = append(rows, row{text: text, item: call, state: call.State(), first: i == 0})
			}
		}
	case several && itsState == transcript.Running:
		// While it runs, the call it's on shows too.
		now := *step.Calls[len(step.Calls)-1]
		for _, call := range step.Calls {
			if call.State() == transcript.Running {
				now = *call
			}
		}
		now.Open = false
		add(p.callRows(&now, nested)[0])
	case !several && step.Open:
		call := step.Calls[0]
		// The tool is named above, so only the file is missing from an edit's detail.
		_, isEdit := call.Input["old_string"]
		_, isWrite := call.Input["content"]
		if file := call.InputText("file_path"); file != "" && (isEdit || isWrite) {
			add(nested + dim(cut(p.short(file), p.width-4)))
		}
		for _, text := range p.detail(call, "  ") {
			add(text)
		}
	case !several && step.Calls[0].State() == transcript.Failed:
		add(nested + red(cut(p.failure(step.Calls[0]), p.width-4)))
	}
	return rows
}

// How much of a brief shows until it's opened.
const toldLines = 3

// toldRows are what the agent was told: its brief, or a later message.
func (p painter) toldRows(i *transcript.Item) []row {
	lines := markdown(i.Text, min(p.width-6, 110))
	mark := "  "
	if len(lines) > toldLines+1 {
		mark = "▼ "
		if !i.Open {
			more := len(lines) - toldLines
			mark, lines = "▶ ", append(lines[:toldLines:toldLines], dim(fmt.Sprintf("… %d more lines", more)))
		}
	}
	rows := []row{{text: "  " + dim(mark) + bold(i.Told), item: i, state: i.State(), first: true}}
	for _, line := range lines {
		rows = append(rows, row{text: "    " + line, item: i, state: i.State()})
	}
	return rows
}

// rows are the lines of one item.
func (p painter) rows(i *transcript.Item) []row {
	p.width = max(30, p.width)
	// Messages don't fill a wide pane: very long lines are hard to read.
	if i.IsMessage() {
		var rows []row
		for _, text := range markdown(i.Text, min(p.width-4, 110)) {
			if text != "" {
				text = "  " + text
			}
			rows = append(rows, row{text: text, item: i})
		}
		return rows
	}
	// Two columns stay clear on the right, as the marks leave on the left.
	p.width -= 2
	if i.Told != "" {
		return p.toldRows(i)
	}
	if !i.IsCall {
		return p.stepRows(i)
	}
	var rows []row
	for n, text := range p.callRows(i, "  ") {
		rows = append(rows, row{text: text, item: i, state: i.State(), first: n == 0})
	}
	return rows
}

// layout is all rows, with a blank one around messages and steps. A step, or a run of
// calls with no message, also gets a row of its own background above and below.
func layout(items []*transcript.Item, rowsOf func(*transcript.Item) []row) []row {
	alone := func(at int) bool { return at >= 0 && at < len(items) && items[at].IsCall }
	pad := func(r row) row { return row{item: r.item, state: r.state} }
	var all []row
	for at, each := range items {
		rows := rowsOf(each)
		if len(rows) == 0 {
			continue
		}
		joinsAbove, joinsBelow := alone(at) && alone(at-1), alone(at) && alone(at+1)
		if len(all) > 0 && !joinsAbove {
			all = append(all, row{})
		}
		if !joinsAbove && !each.IsMessage() {
			all = append(all, pad(rows[0]))
		}
		all = append(all, rows...)
		if !joinsBelow && !each.IsMessage() {
			all = append(all, pad(rows[len(rows)-1]))
		}
	}
	return all
}

// WithEffort is a model's name, or what stands in for it, with a worker's effort beside
// it. Without one it's the name alone: hench doesn't know what the agent does then.
func WithEffort(name, effort string) string { return clean(strings.TrimSpace(name + " " + effort)) }

func header(w *worker.Worker, turn int) string {
	home, _ := os.UserHomeDir()
	agent, model := w.Agent, w.Model
	if model == "" {
		agent = WithEffort(agent, w.Effort)
	} else {
		model = WithEffort(model, w.Effort)
	}
	parts := []string{}
	for _, part := range []string{agent, model, strings.Replace(w.Cwd, home, "~", 1)} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if turn > 1 {
		parts = append(parts, fmt.Sprintf("turn %d", turn))
	}
	return "  " + bold(w.Name) + " " + dim(strings.Join(parts, " · "))
}

// windowTitle names the worker where many programs are listed, such as Rex's sidebar.
func windowTitle(w *worker.Worker) string {
	model := w.Model[strings.LastIndexByte(w.Model, '/')+1:]
	if model == "" {
		model = w.Agent
	}
	return oneLine(w.Name+" · "+WithEffort(model, w.Effort), 80)
}

// footer says how a turn ended.
func footer(r worker.Result) string {
	took := ""
	if r.DurationMS > 0 {
		took = " in " + shortTime(time.Duration(r.DurationMS)*time.Millisecond)
	}
	text := red("✗ failed" + took + ": " + clean(r.Reason))
	if r.OK {
		text = green("✓ " + r.Reason + took)
	} else if r.State == worker.Asking {
		text = yellow("? " + r.Reason)
	} else if r.State == worker.Stopped {
		text = "■ stopped" + took
	}
	if r.Usage != nil && r.Usage.Input > 0 {
		text += dim(" · " + r.Usage.String())
	}
	if len(r.Denied) > 0 {
		text += red(fmt.Sprintf(" · %d denied", len(r.Denied)))
	}
	return bold(text)
}
