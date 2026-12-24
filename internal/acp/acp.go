// Package acp has the part of the Agent Client Protocol, version 2, that hench writes and
// reads. Every log is a list of `session/update` notifications, whichever agent ran.
// https://agentclientprotocol.com/protocol/v2/overview
package acp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// Notification is a line of a log.
type Notification struct {
	JSONRPC string       `json:"jsonrpc"`
	Method  string       `json:"method"`
	Params  UpdateParams `json:"params"`
}

// UpdateParams says which session an update is of.
type UpdateParams struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
	Meta      *LogMeta        `json:"_meta,omitempty"`
}

// LogMeta is what hench adds to each update in the log.
type LogMeta struct {
	At int64 `json:"hench/at,omitempty"` // In milliseconds since 1970.
}

// Usage counts the tokens of a turn. Those read from the cache cost much less.
type Usage struct {
	Input  int64 `json:"input"`
	Cached int64 `json:"cached"`
	Output int64 `json:"output"`
}

// Add counts more tokens. Input has the cached ones too.
func (u *Usage) Add(input, cached, output int64) {
	u.Input, u.Cached, u.Output = u.Input+input, u.Cached+cached, u.Output+output
}

// Update is any of the session updates hench uses. Fields that are absent leave
// what was said before unchanged, as ACP's own updates do.
type Update struct {
	Kind string `json:"sessionUpdate"`

	// Messages. Content is one block here, and a list of toolContent for calls.
	MessageID string          `json:"messageId,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`

	// Tool calls.
	ToolCallID string          `json:"toolCallId,omitempty"`
	Name       string          `json:"name,omitempty"`
	Title      string          `json:"title,omitempty"`
	ToolKind   string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`

	// Terminals.
	TerminalID string      `json:"terminalId,omitempty"`
	Command    string      `json:"command,omitempty"`
	Output     *termOutput `json:"output,omitempty"`
	ExitStatus *TermExit   `json:"exitStatus,omitempty"`
	Data       string      `json:"data,omitempty"`

	// The session's state. A nil Background says nothing about background work.
	State      string        `json:"state,omitempty"`
	StopReason string        `json:"stopReason,omitempty"`
	Error      *RPCError     `json:"error,omitempty"`
	Usage      *PromptUsage  `json:"usage,omitempty"`
	Background *[]Background `json:"background,omitempty"`

	// Notices, along with Title.
	Severity    string `json:"severity,omitempty"`
	Description string `json:"description,omitempty"`
}

// Block is a piece of a message.
type Block struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// ToolContent is a piece of what a call gave: a block, a terminal or a diff.
type ToolContent struct {
	Type       string `json:"type"`
	Content    *Block `json:"content,omitempty"`
	TerminalID string `json:"terminalId,omitempty"`
	// A diff: version 2 has a patch, version 1 the old and new text.
	Path    string     `json:"path,omitempty"`
	OldText string     `json:"oldText,omitempty"`
	NewText string     `json:"newText,omitempty"`
	Patch   *diffPatch `json:"patch,omitempty"`
}

type diffPatch struct {
	Text string `json:"text"`
}

type termOutput struct {
	Data string `json:"data"`
}

// TermExit is how a command ended.
type TermExit struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

// Background is something that still runs after the agent went idle.
type Background struct {
	Type       string `json:"type"`
	TerminalID string `json:"terminalId,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
}

// PromptUsage is the tokens as an agent reports them.
type PromptUsage struct {
	Input  int64 `json:"inputTokens"`
	Read   int64 `json:"cachedReadTokens"`
	Write  int64 `json:"cachedWriteTokens"`
	Output int64 `json:"outputTokens"`
}

// RPCError is why a request failed.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Raw is value as JSON.
func Raw(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err) // Only plain data gets here.
	}
	return data
}

// MessageChunk is a part of the message with an id.
func MessageChunk(id, text string) Update {
	return Update{Kind: "agent_message_chunk", MessageID: id, Content: Raw(Block{Type: "text", Text: text})}
}

// TextContent is a call's content when that's just text.
func TextContent(text string) json.RawMessage {
	return Raw([]ToolContent{{Type: "content", Content: &Block{Type: "text", Text: text}}})
}

// StateUpdate says whether the session is running or idle, and with what in the background.
func StateUpdate(state, stopReason string, work []Background) Update {
	if work == nil {
		work = []Background{}
	}
	return Update{Kind: "state_update", State: state, StopReason: stopReason, Background: &work}
}

// ToolKind is ACP's name for what a tool of Claude's or Pi's does.
func ToolKind(name string) string {
	switch strings.ToLower(name) {
	case "bash", "bashoutput", "killshell":
		return "execute"
	case "read", "ls":
		return "read"
	case "edit", "write", "multiedit", "notebookedit":
		return "edit"
	case "grep", "glob", "find", "websearch":
		return "search"
	case "webfetch":
		return "fetch"
	}
	return "other"
}

// ToolTitle says in one line what a call does, from its input.
func ToolTitle(name string, input map[string]any) string {
	for _, key := range []string{"description", "file_path", "pattern", "query", "command"} {
		if text, _ := input[key].(string); text != "" {
			line, _, _ := strings.Cut(text, "\n")
			return line
		}
	}
	return name
}

// DecodeOutput is a terminal's output, which comes in base64.
func DecodeOutput(data string) string {
	text, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return ""
	}
	return string(text)
}

// String says how many tokens were sent and written, as `120k tokens, 93% cached`.
func (u *Usage) String() string {
	total := u.Input + u.Output
	text := fmt.Sprintf("%d tokens", total)
	if total >= 10_000_000 {
		text = fmt.Sprintf("%dM tokens", (total+500_000)/1_000_000)
	} else if total >= 1000 {
		text = fmt.Sprintf("%dk tokens", (total+500)/1000)
	}
	if u.Input > 0 {
		text += fmt.Sprintf(", %d%% cached", u.Cached*100/u.Input)
	}
	return text
}
