package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
	"github.com/umayr/hench/internal/worker"
)

// piAgent runs Pi as `pi -p --mode json`. Pi has no mode that checks its commands,
// so it runs every one it decides to.
type piAgent struct{ config.Agent }

// prepare takes the model and effort from a profile when the settings name a file of
// them. Then no worker can use a model that isn't in it.
func (p piAgent) prepare(w *worker.Worker) error {
	if p.Profiles == "" {
		return nil
	}
	if w.Effort != "" {
		return errors.New("a Pi worker's effort comes from its profile, so it takes no --effort")
	}
	var file struct {
		Default  string `json:"defaultProfile"`
		Profiles map[string]struct{ Model, Effort string }
	}
	if err := disk.ReadJSON(disk.ExpandHome(p.Profiles), &file); err != nil {
		return err
	}
	if w.Model == "" {
		w.Model = file.Default
	}
	profile, found := file.Profiles[w.Model]
	if !found {
		var names []string
		for name := range file.Profiles {
			names = append(names, name)
		}
		slices.Sort(names)
		return fmt.Errorf("%s is not a worker profile; there are: %s", w.Model, strings.Join(names, ", "))
	}
	w.Model, w.Effort = profile.Model, profile.Effort
	return nil
}

func (p piAgent) args(w *worker.Worker, fresh bool) ([]string, error) {
	args := []string{"-p", "--mode", "json", "--session-id", w.Session}
	if fresh {
		args = append(args, "--name", w.Name)
	}
	if w.Model != "" {
		args = append(args, "--model", w.Model)
	}
	if w.Effort != "" {
		args = append(args, "--thinking", w.Effort)
	}
	if w.Light {
		args = append(args, "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates")
		provider, err := piProvider(w.Model)
		if err != nil {
			return nil, err
		}
		args = append(args, provider...)
	}
	return args, nil
}

// The Pi packages that provide models. Without its own, Pi would quietly use another
// model, which may cost money.
var piProviders = map[string]string{"claude-bridge": "pi-claude-bridge"}

func piProvider(model string) ([]string, error) {
	provider, _, _ := strings.Cut(model, "/")
	name := piProviders[provider]
	if name == "" {
		return nil, nil
	}
	home := os.Getenv("PI_CODING_AGENT_DIR")
	if home == "" {
		home = disk.ExpandHome("~/.pi/agent")
	}
	dir := filepath.Join(home, "npm/node_modules", name)
	var manifest struct {
		Pi struct{ Extensions []string }
	}
	if err := disk.ReadJSON(filepath.Join(dir, "package.json"), &manifest); err != nil || len(manifest.Pi.Extensions) == 0 {
		return nil, fmt.Errorf("model %s needs the %s Pi package; install it with: pi install npm:%s", model, name, name)
	}
	var args []string
	for _, file := range manifest.Pi.Extensions {
		args = append(args, "-e", filepath.Join(dir, file))
	}
	return args, nil
}

func (p piAgent) run(ctx context.Context, t *turn) worker.Result {
	args, err := p.args(t.Worker, t.fresh)
	if err == nil && t.Schema != nil {
		var brief []byte
		if brief, err = os.ReadFile(t.files.Brief); err == nil {
			t.files.Brief += ".schema"
			err = os.WriteFile(t.files.Brief, []byte(withSchema(string(brief), t.Schema)), 0o600)
		}
	}
	if err != nil {
		t.complain("%v", err)
		return worker.Result{Reason: err.Error()}
	}
	cmd := exec.Command(p.Program("pi"), args...)
	t.noise = piNoise
	// Workers don't delegate, and don't report as the lead's pane.
	cmd.Env = append(os.Environ(), "PI_SUBAGENT_CHILD=1")
	reader := &PiReader{Emit: t.emit}
	// On SIGINT, Pi exits but leaves the command it was running behind.
	r := reader.outcome(t.stream(ctx, cmd, syscall.SIGTERM, reader.Read))
	matchSchema(&r, t.Schema)
	return r
}

// What Pi prints each time it starts a session by id.
var piNoise = regexp.MustCompile(`^Warning: No (project session found with id|models match pattern) `)

// PiReader turns Pi's JSON events into ACP updates.
type PiReader struct {
	Emit     func(acp.Update)
	last     piMessage
	usage    acp.Usage
	settled  bool
	aborted  bool
	messages int
}

type piMessage struct {
	Role    string `json:"role"`
	Content []struct {
		Type      string         `json:"type"`
		Text      string         `json:"text"`
		Thinking  string         `json:"thinking"`
		ID        string         `json:"id"`
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"content"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
	Usage        struct {
		Input  int64 `json:"input"`
		Read   int64 `json:"cacheRead"`
		Write  int64 `json:"cacheWrite"`
		Output int64 `json:"output"`
	} `json:"usage"`
}

type piEvent struct {
	Type       string          `json:"type"`
	Message    json.RawMessage `json:"message"`
	ToolCallID string          `json:"toolCallId"`
	IsError    bool            `json:"isError"`
	Aborted    bool            `json:"aborted"`
	Result     struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
	} `json:"result"`
}

// Read takes one line of Pi's output.
func (p *PiReader) Read(line []byte) {
	var event piEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "message_end":
		var message piMessage
		// A user's message may hold plain text where an assistant's has a list.
		if json.Unmarshal(event.Message, &message) == nil && message.Role == "assistant" {
			p.last = message
			u := message.Usage
			p.usage.Add(u.Input+u.Read+u.Write, u.Read, u.Output)
			p.message(message)
		}
	case "tool_execution_end":
		p.toolResult(event)
	case "agent_settled":
		p.settled, p.aborted = true, event.Aborted
		p.Emit(acp.StateUpdate("idle", "end_turn", nil))
	}
}

func (p *PiReader) message(message piMessage) {
	for _, part := range message.Content {
		p.messages++
		id := "message-" + strconv.Itoa(p.messages)
		switch part.Type {
		case "text":
			p.Emit(acp.MessageChunk(id, part.Text))
		case "thinking":
			if part.Thinking != "" {
				u := acp.MessageChunk(id, part.Thinking)
				u.Kind = "agent_thought_chunk"
				p.Emit(u)
			}
		case "toolCall":
			input := piInput(part.Arguments)
			p.Emit(acp.Update{
				Kind: "tool_call_update", ToolCallID: part.ID, Name: piName(part.Name), Title: acp.ToolTitle(part.Name, input),
				ToolKind: acp.ToolKind(part.Name), Status: "in_progress", RawInput: acp.Raw(input),
			})
		}
	}
}

// piInput renames a call's input to Claude's names, which the view looks for.
func piInput(input map[string]any) map[string]any {
	named := map[string]any{}
	for key, value := range input {
		switch key {
		case "path":
			named["file_path"] = value
		case "edits":
			var before, after []string
			edits, _ := value.([]any)
			for _, each := range edits {
				edit, _ := each.(map[string]any)
				before = append(before, fmt.Sprint(edit["oldText"]))
				after = append(after, fmt.Sprint(edit["newText"]))
			}
			named["old_string"], named["new_string"] = strings.Join(before, "\n"), strings.Join(after, "\n")
		default:
			named[key] = value
		}
	}
	return named
}

func piName(name string) string {
	if name == "" || strings.HasPrefix(name, "mcp__") {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func (p *PiReader) toolResult(event piEvent) {
	var lines []string
	for _, part := range event.Result.Content {
		if part.Type == "text" {
			lines = append(lines, part.Text)
		} else {
			lines = append(lines, "["+part.Type+"]")
		}
	}
	text := strings.Join(lines, "\n")
	// Each tool has its own: a command's is an object, a read's the file's text.
	var command struct {
		ExitCode int `json:"exit_code"`
	}
	_ = json.Unmarshal(event.Result.Structured, &command)
	if code := command.ExitCode; code != 0 {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), fmt.Sprintf("Command exited with code %d", code)))
		text = fmt.Sprintf("Exit code %d\n%s", code, text)
	}
	u := acp.Update{Kind: "tool_call_update", ToolCallID: event.ToolCallID, Status: "completed", Content: acp.TextContent(text)}
	if event.IsError {
		u.Status = "failed"
	}
	p.Emit(u)
}

// outcome is how the turn ended. Pi exits with 0 whatever happened, so its last
// message says how it went.
func (p *PiReader) outcome(exit string) worker.Result {
	r := worker.Result{Usage: &p.usage}
	var text []string
	for _, part := range p.last.Content {
		if part.Type == "text" {
			text = append(text, part.Text)
		}
	}
	r.Report = strings.Join(text, "\n")
	switch {
	case p.last.ErrorMessage != "":
		r.Reason = p.last.ErrorMessage
	case exit != "":
		r.Reason = "no result, " + exit
	case !p.settled:
		r.Reason = "no result"
	case p.aborted || p.last.StopReason != "stop":
		r.Reason = "ended with " + p.last.StopReason
	default:
		r.OK = true
	}
	return r
}
