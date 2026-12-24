package main

import (
	"encoding/json"
	"fmt"
	"iter"
	"strings"

	"github.com/umayr/hench/internal/acp"
)

// transcript collects the messages and tool calls of a turn from its ACP updates.
type transcript struct {
	items      []*item
	calls      map[string]*item
	terminals  map[string]*terminal
	stopReason string
	// The message whose calls are coming in. It stays running between them.
	step *item
	// The call that was last heard of.
	latest *item
}

// eachCall goes over the calls in the order they were made.
func (t *transcript) eachCall() iter.Seq[*item] {
	return func(yield func(*item) bool) {
		for _, i := range t.items {
			if i.isCall && !yield(i) {
				return
			}
			for _, call := range i.calls {
				if !yield(call) {
					return
				}
			}
		}
	}
}

// current is the call the agent waits for, or else one that runs on beside it.
func (t *transcript) current() *item {
	var current *item
	for call := range t.eachCall() {
		if call.state() == running && (current == nil || current.outlived || !call.outlived) {
			current = call
		}
	}
	return current
}

// nextTurn ends the turn so far and starts another with what the agent was told.
// Ids belong to one turn, so none is carried over.
func (t *transcript) nextTurn(number int, message string) {
	t.end()
	for _, i := range t.items {
		i.message = ""
	}
	t.calls, t.terminals, t.step, t.latest = nil, nil, nil, nil
	t.tell(fmt.Sprintf("Turn %d", number), message)
}

// tell adds what the agent was told.
func (t *transcript) tell(label, message string) {
	t.items = append(t.items, &item{told: label, text: strings.TrimSpace(message), notice: true})
}

// item is a message with the calls made after it, or one call.
type item struct {
	// A message.
	message string // Its id.
	text    string
	calls   []*item
	active  bool
	notice  bool   // Not the agent's words.
	told    string // What the agent was told is called this: its brief, or a turn.

	// A call.
	isCall    bool
	name      string
	title     string
	status    string
	input     map[string]any
	output    string
	answered  bool
	before    string // What an edit replaced, when the input doesn't say.
	after     string
	terminal  *terminal
	outlived  bool // Its command ran on in the background.
	abandoned bool

	open bool
}

// terminal is a command's own output and end, which may come after its call's.
type terminal struct {
	command    string
	output     string
	exit       *acp.TermExit
	background bool
}

// addLine reads a line of the log.
func (t *transcript) addLine(line []byte) {
	var n acp.Notification
	if json.Unmarshal(line, &n) == nil {
		t.add(n.Params.Update)
	}
}

func (t *transcript) add(data json.RawMessage) {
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
			term.exit = u.ExitStatus
		}
	case "terminal_output_chunk":
		t.terminal(u.TerminalID).output += acp.DecodeOutput(u.Data)
	case "notice":
		t.note(strings.Trim(u.Title+": "+u.Description, ": "))
		t.step.notice = true
	case "state_update":
		if u.State == "idle" && u.StopReason != "" {
			t.stopReason = u.StopReason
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
func (t *transcript) say(id, text string, whole bool) {
	if whole {
		for _, each := range t.items {
			if !each.isCall && id != "" && each.message == id {
				each.text = text
				return
			}
		}
	}
	if t.step != nil && t.step.message == id && len(t.step.calls) == 0 {
		t.step.text += text
		return
	}
	if strings.TrimSpace(text) != "" {
		t.note(text)
		t.step.message = id
	}
}

// note adds a message of its own.
func (t *transcript) note(text string) {
	if t.step != nil {
		t.step.active = false
	}
	t.step = &item{text: text, active: true}
	t.items = append(t.items, t.step)
}

func (t *transcript) terminal(id string) *terminal {
	if t.terminals == nil {
		t.terminals = map[string]*terminal{}
	}
	if t.terminals[id] == nil {
		t.terminals[id] = &terminal{}
	}
	return t.terminals[id]
}

func (t *transcript) call(u acp.Update) {
	call := t.calls[u.ToolCallID]
	defer func() { t.latest = call }()
	if call == nil {
		if t.calls == nil {
			t.calls = map[string]*item{}
		}
		call = &item{isCall: true}
		t.calls[u.ToolCallID] = call
		if t.step != nil {
			t.step.calls = append(t.step.calls, call)
		} else {
			t.items = append(t.items, call)
		}
	}
	if u.Name != "" {
		call.name = u.Name
	}
	if u.Title != "" {
		call.title = u.Title
	}
	if call.name == "" {
		call.name = kindName(u.ToolKind)
	}
	if u.Status != "" {
		call.status = u.Status
	}
	if u.RawInput != nil {
		var input map[string]any
		if json.Unmarshal(u.RawInput, &input) == nil {
			call.input = input
		}
	}
	var contents []acp.ToolContent
	if u.Content != nil && json.Unmarshal(u.Content, &contents) == nil {
		call.output, call.answered = "", false
		for _, c := range contents {
			t.fill(call, c)
		}
	}
	if call.status == "completed" || call.status == "failed" {
		call.answered = true
	}
	if call.terminal != nil && call.status == "completed" && call.terminal.background {
		call.outlived = true
	}
}

func (t *transcript) fill(call *item, c acp.ToolContent) {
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
		call.answered = true
	case c.Type == "terminal":
		call.terminal = t.terminal(c.TerminalID)
	case c.Type == "diff":
		if c.Patch != nil {
			call.after = c.Patch.Text
		} else {
			call.before, call.after = c.OldText, c.NewText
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

// end says that the turn is over, so that nothing in it is still running.
func (t *transcript) end() {
	if t.step != nil {
		t.step.active = false
	}
	for _, call := range t.calls {
		if call.state() == running {
			call.abandoned = true
		}
	}
}

func (t *transcript) lastMessage() string {
	for i := len(t.items) - 1; i >= 0; i-- {
		if !t.items[i].isCall && !t.items[i].notice {
			return strings.TrimSpace(t.items[i].text)
		}
	}
	return ""
}

// The states a row can be in, which colour it.
type state int

const (
	plain state = iota
	running
	succeeded
	failed
	mixed
	stopped
	asking
)

func (i *item) state() state {
	if i.isCall {
		return i.callState()
	} else if i.told != "" {
		return stopped // It has no colour of its own.
	}
	count := map[state]int{}
	for _, call := range i.calls {
		count[call.state()]++
	}
	switch {
	case i.active || count[running] > 0:
		return running
	case count[failed] == len(i.calls) && count[failed] > 0:
		return failed
	case count[failed] > 0:
		return mixed
	case count[stopped] > 0:
		return stopped
	}
	return succeeded
}

func (i *item) callState() state {
	switch {
	case i.abandoned:
		return stopped
	case i.status == "failed":
		return failed
	case i.status == "cancelled":
		return stopped
	case i.status != "completed":
		return running
	case i.terminal == nil:
		return succeeded
	case i.terminal.background:
		return running
	case i.terminal.exit == nil:
		return succeeded
	case i.terminal.exit.Signal != "":
		return stopped
	case i.terminal.exit.ExitCode != nil && *i.terminal.exit.ExitCode != 0:
		return failed
	}
	return succeeded
}

// result is a call's output: its own, or its terminal's.
func (i *item) result() string {
	if i.terminal != nil && strings.TrimSpace(i.output) == "" {
		return i.terminal.output
	}
	return i.output
}

func (i *item) inputText(key string) string {
	text, _ := i.input[key].(string)
	return text
}

// command is the shell command a call runs, if it does.
func (i *item) command() string {
	if command := i.inputText("command"); command != "" || i.terminal == nil {
		return command
	}
	return i.terminal.command
}

func (i *item) isMessage() bool { return !i.isCall && len(i.calls) == 0 && i.told == "" }
