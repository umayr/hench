package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// The part of the Agent Client Protocol, version 2, that hench writes and reads.
// Every log is a list of `session/update` notifications, whichever agent ran.
// https://agentclientprotocol.com/protocol/v2/overview

type notification struct {
	JSONRPC string       `json:"jsonrpc"`
	Method  string       `json:"method"`
	Params  updateParams `json:"params"`
}

type updateParams struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
	Meta      *logMeta        `json:"_meta,omitempty"`
}

// logMeta is what hench adds to each update in the log.
type logMeta struct {
	At int64 `json:"hench/at,omitempty"` // In milliseconds since 1970.
}

// usage counts the tokens of a turn. Those read from the cache cost much less.
type usage struct {
	Input  int64 `json:"input"`
	Cached int64 `json:"cached"`
	Output int64 `json:"output"`
}

func (u *usage) add(input, cached, output int64) {
	u.Input, u.Cached, u.Output = u.Input+input, u.Cached+cached, u.Output+output
}

// update is any of the session updates hench uses. Fields that are absent leave
// what was said before unchanged, as ACP's own updates do.
type update struct {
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
	ExitStatus *termExit   `json:"exitStatus,omitempty"`
	Data       string      `json:"data,omitempty"`

	// The session's state. A nil Background says nothing about background work.
	State      string        `json:"state,omitempty"`
	StopReason string        `json:"stopReason,omitempty"`
	Error      *rpcError     `json:"error,omitempty"`
	Usage      *acpUsage     `json:"usage,omitempty"`
	Background *[]background `json:"background,omitempty"`

	// Notices, along with Title.
	Severity    string `json:"severity,omitempty"`
	Description string `json:"description,omitempty"`
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type toolContent struct {
	Type       string `json:"type"`
	Content    *block `json:"content,omitempty"`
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

type termExit struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

type background struct {
	Type       string `json:"type"`
	TerminalID string `json:"terminalId,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
}

type acpUsage struct {
	Input  int64 `json:"inputTokens"`
	Read   int64 `json:"cachedReadTokens"`
	Write  int64 `json:"cachedWriteTokens"`
	Output int64 `json:"outputTokens"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func raw(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err) // Only plain data gets here.
	}
	return data
}

func messageChunk(id, text string) update {
	return update{Kind: "agent_message_chunk", MessageID: id, Content: raw(block{"text", text})}
}

func textContent(text string) json.RawMessage {
	return raw([]toolContent{{Type: "content", Content: &block{"text", text}}})
}

func stateUpdate(state, stopReason string, work []background) update {
	if work == nil {
		work = []background{}
	}
	return update{Kind: "state_update", State: state, StopReason: stopReason, Background: &work}
}

// toolKind is ACP's name for what a tool of Claude's or Pi's does.
func toolKind(name string) string {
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

// toolTitle says in one line what a call does, from its input.
func toolTitle(name string, input map[string]any) string {
	for _, key := range []string{"description", "file_path", "pattern", "query", "command"} {
		if text, _ := input[key].(string); text != "" {
			line, _, _ := strings.Cut(text, "\n")
			return line
		}
	}
	return name
}

func decodeOutput(data string) string {
	text, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return ""
	}
	return string(text)
}

// String says how many tokens were sent and written, as `120k tokens, 93% cached`.
func (u *usage) String() string {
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
