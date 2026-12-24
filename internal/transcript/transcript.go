// Package transcript turns the logs of turns into the messages and tool calls people read.
package transcript

import (
	"encoding/json"
	"fmt"
	"iter"
	"strings"

	"github.com/umayr/hench/internal/acp"
)

// Transcript collects the messages and tool calls of a turn from its ACP updates.
type Transcript struct {
	Items      []*Item
	calls      map[string]*Item
	terminals  map[string]*terminal
	StopReason string
	// The message whose calls are coming in. It stays running between them.
	Step *Item
	// The call that was last heard of.
	latest *Item
}

// EachCall goes over the calls in the order they were made.
func (t *Transcript) EachCall() iter.Seq[*Item] {
	return func(yield func(*Item) bool) {
		for _, i := range t.Items {
			if i.IsCall && !yield(i) {
				return
			}
			for _, call := range i.Calls {
				if !yield(call) {
					return
				}
			}
		}
	}
}

// Current is the call the agent waits for, or else one that runs on beside it.
func (t *Transcript) Current() *Item {
	var current *Item
	for call := range t.EachCall() {
		if call.State() == Running && (current == nil || current.Outlived || !call.Outlived) {
			current = call
		}
	}
	return current
}

// NextTurn ends the turn so far and starts another with what the agent was told.
// Ids belong to one turn, so none is carried over.
func (t *Transcript) NextTurn(number int, message string) {
	t.End()
	for _, i := range t.Items {
		i.message = ""
	}
	t.calls, t.terminals, t.Step, t.latest = nil, nil, nil, nil
	t.Tell(fmt.Sprintf("Turn %d", number), message)
}

// Tell adds what the agent was told.
func (t *Transcript) Tell(label, message string) {
	t.Items = append(t.Items, &Item{Told: label, Text: strings.TrimSpace(message), notice: true})
}

// Item is a message with the calls made after it, or one call.
type Item struct {
	// A message.
	message string // Its id.
	Text    string
	Calls   []*Item
	Active  bool
	notice  bool   // Not the agent's words.
	Told    string // What the agent was told is called this: its brief, or a turn.

	// A call.
	IsCall    bool
	Name      string
	Title     string
	status    string
	Input     map[string]any
	output    string
	Answered  bool
	Before    string // What an edit replaced, when the input doesn't say.
	After     string
	Terminal  *terminal
	Outlived  bool // Its command ran on in the background.
	abandoned bool

	Open bool
}

// terminal is a command's own output and end, which may come after its call's.
type terminal struct {
	command    string
	output     string
	Exit       *acp.TermExit
	background bool
}

// AddLine reads a line of the log.
func (t *Transcript) AddLine(line []byte) {
	var n acp.Notification
	if json.Unmarshal(line, &n) == nil {
		t.Add(n.Params.Update)
	}
}

// Add takes in one update. It skips what hench has no use for.
func (t *Transcript) Add(data json.RawMessage) {
	var u acp.Update
	if json.Unmarshal(data, &u) != nil {
		return
	}
	switch u.Kind {
	case "agent_message_chunk":
		var b acp.Block
		if json.Unmarshal(u.Content, &b) == nil {
			t.say(u.MessageID, b.Text, false)
		}
	case "agent_message":
		var blocks []acp.Block
		_ = json.Unmarshal(u.Content, &blocks)
		var text strings.Builder
		for _, b := range blocks {
			text.WriteString(b.Text)
		}
		t.say(u.MessageID, text.String(), true)
	case "tool_call_update":
		t.call(u)
	case "tool_call_content_chunk":
		var c acp.ToolContent
		if call := t.calls[u.ToolCallID]; call != nil && json.Unmarshal(u.Content, &c) == nil {
			t.fill(call, c)
		}
	case "terminal_update":
		term := t.terminal(u.TerminalID)
		if u.Command != "" {
			term.command = u.Command
		}
		if u.Output != nil {
			term.output = acp.DecodeOutput(u.Output.Data)
		}
		if u.ExitStatus != nil {
			term.Exit = u.ExitStatus
		}
	case "terminal_output_chunk":
		t.terminal(u.TerminalID).output += acp.DecodeOutput(u.Data)
	case "notice":
		t.note(strings.Trim(u.Title+": "+u.Description, ": "))
		t.Step.notice = true
	case "state_update":
		if u.State == "idle" && u.StopReason != "" {
			t.StopReason = u.StopReason
		}
		if u.Background != nil {
			for _, term := range t.terminals {
				term.background = false
			}
			for _, work := range *u.Background {
				if work.TerminalID != "" {
					t.terminal(work.TerminalID).background = true
				}
			}
		}
	}
}

// say adds to a message, or starts one. Text after a call is a new message, even
// when the agent gives it the same id.
func (t *Transcript) say(id, text string, whole bool) {
	if whole {
		for _, each := range t.Items {
			if !each.IsCall && id != "" && each.message == id {
				each.Text = text
				return
			}
		}
	}
	if t.Step != nil && t.Step.message == id && len(t.Step.Calls) == 0 {
		t.Step.Text += text
		return
	}
	if strings.TrimSpace(text) != "" {
		t.note(text)
		t.Step.message = id
	}
}

// note adds a message of its own.
func (t *Transcript) note(text string) {
	if t.Step != nil {
		t.Step.Active = false
	}
	t.Step = &Item{Text: text, Active: true}
	t.Items = append(t.Items, t.Step)
}

func (t *Transcript) terminal(id string) *terminal {
	if t.terminals == nil {
		t.terminals = map[string]*terminal{}
	}
	if t.terminals[id] == nil {
		t.terminals[id] = &terminal{}
	}
	return t.terminals[id]
}

func (t *Transcript) call(u acp.Update) {
	call := t.calls[u.ToolCallID]
	defer func() { t.latest = call }()
	if call == nil {
		if t.calls == nil {
			t.calls = map[string]*Item{}
		}
		call = &Item{IsCall: true}
		t.calls[u.ToolCallID] = call
		if t.Step != nil {
			t.Step.Calls = append(t.Step.Calls, call)
		} else {
			t.Items = append(t.Items, call)
		}
	}
	if u.Name != "" {
		call.Name = u.Name
	}
	if u.Title != "" {
		call.Title = u.Title
	}
	if call.Name == "" {
		call.Name = kindName(u.ToolKind)
	}
	if u.Status != "" {
		call.status = u.Status
	}
	if u.RawInput != nil {
		var input map[string]any
		if json.Unmarshal(u.RawInput, &input) == nil {
			call.Input = input
		}
	}
	var contents []acp.ToolContent
	if u.Content != nil && json.Unmarshal(u.Content, &contents) == nil {
		call.output, call.Answered = "", false
		for _, c := range contents {
			t.fill(call, c)
		}
	}
	if call.status == "completed" || call.status == "failed" {
		call.Answered = true
	}
	if call.Terminal != nil && call.status == "completed" && call.Terminal.background {
		call.Outlived = true
	}
}

func (t *Transcript) fill(call *Item, c acp.ToolContent) {
	switch {
	case c.Content != nil:
		text := c.Content.Text
		if text == "" && c.Content.Type != "text" {
			text = "[" + c.Content.Type + "]"
		}
		if call.output != "" {
			text = "\n" + text
		}
		call.output += text
		call.Answered = true
	case c.Type == "terminal":
		call.Terminal = t.terminal(c.TerminalID)
	case c.Type == "diff":
		if c.Patch != nil {
			call.After = c.Patch.Text
		} else {
			call.Before, call.After = c.OldText, c.NewText
		}
	}
}

// kindName names a tool by what it does, for agents that don't name their tools.
func kindName(kind string) string {
	names := map[string]string{
		"read": "Read", "edit": "Edit", "delete": "Delete", "move": "Move", "search": "Search",
		"execute": "Run", "think": "Think", "fetch": "Fetch",
	}
	if name := names[kind]; name != "" {
		return name
	}
	return "Tool"
}

// End says that the turn is over, so that nothing in it is still running.
func (t *Transcript) End() {
	if t.Step != nil {
		t.Step.Active = false
	}
	for _, call := range t.calls {
		if call.State() == Running {
			call.abandoned = true
		}
	}
}

// LastMessage is what the agent said last, or empty.
func (t *Transcript) LastMessage() string {
	for i := len(t.Items) - 1; i >= 0; i-- {
		if !t.Items[i].IsCall && !t.Items[i].notice {
			return strings.TrimSpace(t.Items[i].Text)
		}
	}
	return ""
}

// State is what a message or call shows as, which colours it.
type State int

const (
	Plain State = iota
	Running
	Succeeded
	Failed
	Mixed
	Stopped
	Asking
)

// State is a call's own or, for a message, what its calls add up to.
func (i *Item) State() State {
	if i.IsCall {
		return i.callState()
	} else if i.Told != "" {
		return Stopped // It has no colour of its own.
	}
	count := map[State]int{}
	for _, call := range i.Calls {
		count[call.State()]++
	}
	switch {
	case i.Active || count[Running] > 0:
		return Running
	case count[Failed] == len(i.Calls) && count[Failed] > 0:
		return Failed
	case count[Failed] > 0:
		return Mixed
	case count[Stopped] > 0:
		return Stopped
	}
	return Succeeded
}

func (i *Item) callState() State {
	switch {
	case i.abandoned:
		return Stopped
	case i.status == "failed":
		return Failed
	case i.status == "cancelled":
		return Stopped
	case i.status != "completed":
		return Running
	case i.Terminal == nil:
		return Succeeded
	case i.Terminal.background:
		return Running
	case i.Terminal.Exit == nil:
		return Succeeded
	case i.Terminal.Exit.Signal != "":
		return Stopped
	case i.Terminal.Exit.ExitCode != nil && *i.Terminal.Exit.ExitCode != 0:
		return Failed
	}
	return Succeeded
}

// Result is a call's output: its own, or its terminal's.
func (i *Item) Result() string {
	if i.Terminal != nil && strings.TrimSpace(i.output) == "" {
		return i.Terminal.output
	}
	return i.output
}

// InputText is a part of a call's input, if that's text.
func (i *Item) InputText(key string) string {
	text, _ := i.Input[key].(string)
	return text
}

// Command is the shell command a call runs, if it does.
func (i *Item) Command() string {
	if command := i.InputText("command"); command != "" || i.Terminal == nil {
		return command
	}
	return i.Terminal.command
}

// IsMessage says whether it's only words of the agent's.
func (i *Item) IsMessage() bool { return !i.IsCall && len(i.Calls) == 0 && i.Told == "" }
