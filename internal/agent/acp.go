package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// acpAgent runs any agent that speaks the Agent Client Protocol on its input and
// output: version 2, which says when background work is still going, or version 1.
type acpAgent struct{ config.Agent }

// How long a session must stay idle, with no background work, to be over. The agent
// is briefly idle between a background command's end and being woken up by it.
const acpSettle = 3 * time.Second

// How long a turn may go on only because something is left in the background, such as
// a server the agent forgot. The settings can say otherwise.
const acpBackground = time.Hour

func (a acpAgent) prepare(w *worker.Worker) error {
	if w.Light {
		return fmt.Errorf("%s has no --light: hench can't change what an ACP agent loads", w.Agent)
	}
	return nil
}

// acpClient is one connection to an agent.
type acpClient struct {
	*turn
	config  config.Agent
	in      io.WriteCloser
	version int

	mu      sync.Mutex
	next    int
	waiting map[int]chan rpcMessage
	// An older session's history is being replayed, which isn't part of this turn.
	replaying bool
	idle      bool
	failure   *acp.RPCError
	pending   []acp.Background
	since     time.Time // When it went idle with work left in the background.
	last      transcript.Transcript
	usage     acp.Usage
	denied    []string
	message   int // For version 1, whose messages have no ids.
	speaking  bool
	changed   chan struct{}
	gone      chan struct{}
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acp.RPCError   `json:"error,omitempty"`
}

var errGone = errors.New("the agent ended")

func (a acpAgent) run(ctx context.Context, t *turn) worker.Result {
	c := &acpClient{
		turn: t, config: a.Agent, waiting: map[int]chan rpcMessage{},
		changed: make(chan struct{}, 1), gone: make(chan struct{}),
	}
	cmd := exec.Command("/bin/sh", "-c", "exec "+a.ACP)
	in, err := cmd.StdinPipe()
	if err != nil {
		return worker.Result{Reason: err.Error()}
	}
	c.in = in
	lines := &lineWriter{line: func(line []byte) {
		_, _ = t.raw.Write(append(line, '\n'))
		c.receive(ctx, line)
	}}
	cmd.Stdout = lines
	if err := t.start(cmd); err != nil {
		t.complain("%v", err)
		return worker.Result{Reason: err.Error()}
	}
	ended := t.watchStop(ctx, cmd, func() { c.notify("session/cancel", map[string]any{"sessionId": t.Session}) })
	var exit string
	go func() {
		exit = exitStatus(cmd, cmd.Wait())
		close(c.gone)
	}()

	err = c.converse(ctx)
	// The turn is over now, though the agent isn't: what stops it from here on is too late.
	t.cut = context.Cause(ctx)
	// The session is kept by the agent, so its process can go.
	_ = in.Close()
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.gone:
	case <-time.After(worker.AgentPatience):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-c.gone
	}
	ended()
	if err != nil {
		t.family.Kill()
	}

	r := worker.Result{OK: err == nil, Report: c.last.LastMessage(), Denied: c.denied}
	if c.usage != (acp.Usage{}) {
		r.Usage = &c.usage
	}
	if errors.Is(err, errGone) {
		r.Reason = "no result, " + exit
	} else if err != nil {
		r.Reason = err.Error()
	}
	if err != nil {
		t.complain("%s", r.Reason)
	}
	matchSchema(&r, t.Schema)
	return r
}

// converse opens the session, sends the brief and waits until the work is over.
func (c *acpClient) converse(ctx context.Context) error {
	brief, err := os.ReadFile(c.files.Brief)
	if err != nil {
		return err
	}
	info := map[string]any{"name": "hench", "version": c.turn.version}
	var hello struct {
		Version      int `json:"protocolVersion"`
		Capabilities struct {
			LoadSession bool `json:"loadSession"`
			Session     struct {
				Resume json.RawMessage `json:"resume"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	// Both versions' fields: an agent that has no version 2 answers with 1.
	err = c.call("initialize", map[string]any{
		"protocolVersion": 2, "info": info, "clientInfo": info,
		"capabilities": map[string]any{}, "clientCapabilities": map[string]any{},
	}, &hello)
	if err != nil {
		return err
	}
	c.version = hello.Version

	var session struct {
		ID      string `json:"sessionId"`
		Options []struct {
			ConfigID string `json:"configId"`
			ID       string `json:"id"` // Its name in version 1.
			Category string `json:"category"`
		} `json:"configOptions"`
	}
	open := map[string]any{"cwd": c.Cwd, "mcpServers": []any{}}
	method := "session/new"
	if !c.fresh {
		open["sessionId"] = c.Session
		method = "session/resume"
		if c.version == 1 && hello.Capabilities.Session.Resume == nil {
			if !hello.Capabilities.LoadSession {
				return errors.New("the agent can't resume a session")
			}
			method = "session/load"
		}
	}
	c.replaying = true // Nothing is being received yet.
	if err := c.call(method, open, &session); err != nil {
		return err
	}
	c.mu.Lock()
	c.replaying = false
	if session.ID != "" {
		c.Session = session.ID
	}
	c.mu.Unlock()
	if err := c.Save(); err != nil {
		return err
	}

	options := map[string]any{}
	for id, value := range c.config.Options {
		options[id] = value
	}
	named := func(category string) string {
		for _, option := range session.Options {
			if option.Category == category {
				return option.ConfigID + option.ID
			}
		}
		return category
	}
	if c.Model != "" {
		options[named("model")] = c.Model
	}
	if c.Effort != "" {
		options[named("thought_level")] = c.Effort
	}
	for id, value := range options {
		if err := c.setOption(id, value); err != nil {
			return fmt.Errorf("option %s: %w", id, err)
		}
	}
	if ctx.Err() != nil {
		return errors.New("stopped")
	}

	prompt := map[string]any{"sessionId": c.Session, "prompt": []acp.Block{{Type: "text", Text: withSchema(string(brief), c.Schema)}}}
	if c.version == 1 {
		return c.promptV1(prompt)
	}
	// Only being idle after this counts.
	c.mu.Lock()
	c.idle = false
	c.mu.Unlock()
	if err := c.call("session/prompt", prompt, nil); err != nil {
		return err
	}
	return c.untilOver(ctx)
}

func (c *acpClient) setOption(id string, value any) error {
	params := map[string]any{"sessionId": c.Session, "configId": id, "value": value}
	if _, isBool := value.(bool); isBool {
		params["type"] = "boolean"
	} else if c.version != 1 {
		params["type"] = "id"
	}
	return c.call("session/set_config_option", params, nil)
}

// promptV1 sends the brief in version 1, whose answer comes when the turn is over.
func (c *acpClient) promptV1(prompt any) error {
	var answer struct {
		StopReason string           `json:"stopReason"`
		Usage      *acp.PromptUsage `json:"usage"`
	}
	if err := c.call("session/prompt", prompt, &answer); err != nil {
		return err
	}
	c.count(answer.Usage)
	c.emit(acp.StateUpdate("idle", answer.StopReason, nil))
	c.complain("this agent speaks ACP version 1, which can't tell whether a command it left in the background is still running")
	return stopError(answer.StopReason, nil)
}

func stopError(reason string, failure *acp.RPCError) error {
	switch {
	case failure != nil:
		return errors.New(failure.Message)
	case reason == "" || reason == "end_turn":
		return nil
	}
	return errors.New("ended with " + reason)
}

// untilOver waits until the session has been idle for a while with nothing left
// running in the background.
func (c *acpClient) untilOver(ctx context.Context) error {
	limit := acpBackground
	if c.config.Background != "" {
		limit, _ = config.ParseDuration(c.config.Background) // Checked with the settings.
	}
	var quiet, tooLong <-chan time.Time
	for {
		select {
		case <-c.gone:
			return errGone
		case <-quiet:
			c.mu.Lock()
			defer c.mu.Unlock()
			return stopError(c.last.StopReason, c.failure)
		case <-tooLong:
			c.complain("ended the turn: it left something running in the background for %s", limit)
			c.mu.Lock()
			defer c.mu.Unlock()
			return stopError(c.last.StopReason, c.failure)
		case <-c.changed:
			c.mu.Lock()
			quiet, tooLong = nil, nil
			switch {
			case !c.idle:
				c.since = time.Time{}
			case len(c.pending) == 0 || ctx.Err() != nil:
				quiet = time.After(acpSettle)
			default:
				if c.since.IsZero() {
					c.since = time.Now()
				}
				tooLong = time.After(limit - time.Since(c.since))
			}
			c.mu.Unlock()
		}
	}
}

func (c *acpClient) send(message rpcMessage) {
	message.JSONRPC = "2.0"
	c.mu.Lock()
	defer c.mu.Unlock()
	// A failed write means the agent is gone, which c.gone reports.
	_, _ = c.in.Write(append(acp.Raw(message), '\n'))
}

func (c *acpClient) notify(method string, params any) {
	c.send(rpcMessage{Method: method, Params: acp.Raw(params)})
}

func (c *acpClient) call(method string, params, answer any) error {
	reply := make(chan rpcMessage, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.waiting[id] = reply
	c.mu.Unlock()
	c.send(rpcMessage{ID: json.RawMessage(strconv.Itoa(id)), Method: method, Params: acp.Raw(params)})
	select {
	case <-c.gone:
		return errGone
	case message := <-reply:
		if message.Error != nil {
			return fmt.Errorf("%s: %s", method, message.Error.Message)
		}
		if answer == nil {
			return nil
		}
		return json.Unmarshal(message.Result, answer)
	}
}

func (c *acpClient) receive(ctx context.Context, line []byte) {
	var message rpcMessage
	if json.Unmarshal(line, &message) != nil {
		return
	}
	switch {
	case message.Method == "session/update":
		c.update(message.Params)
	case message.Method == "session/request_permission":
		// Not answered here: the agent may be waiting for hench to read on.
		go c.permission(ctx, message)
	case message.Method != "" && message.ID != nil:
		go c.send(rpcMessage{ID: message.ID, Error: &acp.RPCError{Code: -32601, Message: "hench doesn't do " + message.Method}})
	case message.Method == "":
		id, _ := strconv.Atoi(string(message.ID))
		c.mu.Lock()
		reply := c.waiting[id]
		delete(c.waiting, id)
		c.mu.Unlock()
		if reply != nil {
			reply <- message
		}
	}
}

// permission answers for the user, who isn't there: no, unless the settings say so.
func (c *acpClient) permission(ctx context.Context, message rpcMessage) {
	var ask struct {
		Title   string     `json:"title"`
		Call    acp.Update `json:"toolCall"` // What version 1 has instead.
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(message.Params, &ask)
	want := "reject_once"
	if c.config.Allow && ctx.Err() == nil {
		want = "allow_once"
	} else {
		title := ask.Title
		if title == "" {
			title = ask.Call.Title
		}
		c.mu.Lock()
		c.denied = append(c.denied, title)
		c.mu.Unlock()
	}
	outcome := map[string]any{"outcome": "cancelled"}
	for _, option := range ask.Options {
		if option.Kind == want {
			outcome = map[string]any{"outcome": "selected", "optionId": option.ID}
		}
	}
	c.send(rpcMessage{ID: message.ID, Result: acp.Raw(map[string]any{"outcome": outcome})})
}

func (c *acpClient) update(params json.RawMessage) {
	var p acp.UpdateParams
	if json.Unmarshal(params, &p) != nil {
		return
	}
	var u acp.Update
	_ = json.Unmarshal(p.Update, &u)
	c.mu.Lock()
	defer c.mu.Unlock()
	// Another session's updates are a subagent's, which the main session sums up.
	if c.replaying || p.SessionID != c.Session {
		return
	}
	if c.version == 1 {
		p.Update = c.modern(u, p.Update)
	}
	c.pass(p.Update)
	if u.Kind != "state_update" {
		// Only messages matter for the report; outputs can be large.
		if u.Kind == "agent_message_chunk" || u.Kind == "agent_message" {
			c.last.Add(p.Update)
		} else if u.Kind == "tool_call_update" || u.Kind == "tool_call" {
			c.last.Step = nil
		}
		return
	}
	c.last.Add(p.Update)
	c.countLocked(u.Usage)
	c.idle = u.State == "idle"
	if c.idle && u.StopReason != "" {
		c.failure = u.Error
	}
	if u.Background != nil {
		c.pending = slices.Clone(*u.Background)
	}
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *acpClient) count(u *acp.PromptUsage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countLocked(u)
}

func (c *acpClient) countLocked(u *acp.PromptUsage) {
	if u != nil {
		c.usage.Add(u.Input+u.Read+u.Write, u.Read, u.Output)
	}
}

// modern makes a version 1 update look like version 2, so that logs have one form.
func (c *acpClient) modern(u acp.Update, data json.RawMessage) json.RawMessage {
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil {
		return data
	}
	switch u.Kind {
	case "tool_call":
		fields["sessionUpdate"] = "tool_call_update"
		c.speaking = false
	case "agent_message_chunk":
		if !c.speaking {
			c.speaking = true
			c.message++
		}
		if u.MessageID == "" {
			fields["messageId"] = "message-" + strconv.Itoa(c.message)
		}
	default:
		return data
	}
	return acp.Raw(fields)
}
