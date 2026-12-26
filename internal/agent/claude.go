package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// claudeAgent runs Claude Code as `claude -p`, in its auto permission mode.
type claudeAgent struct{ config.Agent }

func (c claudeAgent) prepare(w *worker.Worker) error {
	if w.Model == "" {
		w.Model = "sonnet"
	}
	return nil
}

func (c claudeAgent) args(w *worker.Worker, fresh bool) ([]string, error) {
	args := []string{"-p"}
	if fresh {
		args = append(args, "--session-id", w.Session, "--name", w.Name)
	} else {
		args = append(args, "--resume", w.Session)
	}
	args = append(args, "--model", w.Model, "--permission-mode", "auto",
		"--output-format", "stream-json", "--verbose",
		// Lets workers in different folders share the prompt cache.
		"--exclude-dynamic-system-prompt-sections")
	switch {
	case c.Tools != nil:
		args = append(args, "--tools", strings.Join(c.Tools, ","))
	case w.Light:
		args = append(args, "--tools", ClaudeTools)
	default:
		args = append(args, "--disallowedTools", claudeUseless)
	}
	if w.Effort != "" {
		args = append(args, "--effort", w.Effort)
	}
	if w.Schema != nil {
		args = append(args, "--json-schema", string(w.Schema))
	}
	if w.Budget != "" {
		args = append(args, "--max-budget-usd", w.Budget)
	}
	if w.Light {
		light, err := claudeLight()
		if err != nil {
			return nil, err
		}
		args = append(args, light...)
	}
	rules, err := claudeRules(w)
	return append(args, rules...), err
}

// Every tool is described in each request, so a worker gets only those of use to it.
const (
	ClaudeTools = "Bash,Read,Edit,Write,WebSearch,TaskStop"
	// What needs a person or a longer life than a worker's, or delegates. A full
	// worker keeps the rest, since its skills and MCP servers may rely on them.
	claudeUseless = "Task,AskUserQuestion,CronCreate,CronDelete,CronList,EnterPlanMode,ExitPlanMode," +
		"EnterWorktree,ExitWorktree,ListAgents,McpTaskCheck,PushNotification,RemoteTrigger,ReportFindings," +
		"SavePlugin,ScheduleWakeup,SendMessage,SendToProject,SendToProjectContext,Workflow"
)

// claudeLight leaves out the user's hooks, plugins and MCP servers, which cost
// tokens in every worker, but keeps the rules on what it may do.
func claudeLight() ([]string, error) {
	var settings struct {
		AutoMode    json.RawMessage `json:"autoMode,omitempty"`
		Permissions json.RawMessage `json:"permissions,omitempty"`
		Sandbox     json.RawMessage `json:"sandbox,omitempty"`
	}
	if err := disk.ReadJSON(filepath.Join(claudeHome(), "settings.json"), &settings); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	args := []string{"--setting-sources", "project,local", "--strict-mcp-config", "--settings", string(acp.Raw(settings))}
	return args, nil
}

// claudeEnv is the environment with the variables from the user's settings, which a
// light worker doesn't read. They may hold secrets, so they go in no argument or file.
func claudeEnv() ([]string, error) {
	var settings struct{ Env map[string]string }
	if err := disk.ReadJSON(filepath.Join(claudeHome(), "settings.json"), &settings); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	env := os.Environ()
	for name, value := range settings.Env {
		env = append(env, name+"="+value)
	}
	return env, nil
}

// claudeRules gives Claude the instructions it doesn't read itself: the AGENTS.md
// files, and the user's own CLAUDE.md when the worker is light.
func claudeRules(w *worker.Worker) ([]string, error) {
	files := agentsFiles(w.Cwd)
	if w.Light {
		own, _ := filepath.Glob(filepath.Join(claudeHome(), "rules/*.md"))
		files = slices.Concat([]string{filepath.Join(claudeHome(), "CLAUDE.md")}, own, files)
	}
	var rules strings.Builder
	for _, file := range files {
		text, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			// Working without the rules is worse than not working.
			return nil, err
		}
		fmt.Fprintf(&rules, "Instructions from %s:\n\n%s\n\n", file, strings.TrimSpace(string(text)))
	}
	if rules.Len() == 0 {
		return nil, nil
	}
	file := filepath.Join(w.Dir, "rules.md")
	return []string{"--append-system-prompt-file", file}, os.WriteFile(file, []byte(rules.String()), 0o600)
}

func claudeHome() string {
	if home := os.Getenv("CLAUDE_CONFIG_DIR"); home != "" {
		return home
	}
	return disk.ExpandHome("~/.claude")
}

// agentsFiles lists the AGENTS.md files for a folder, from the top of its repository
// down. Those that a CLAUDE.md beside them brings in are left out: Claude reads it.
func agentsFiles(cwd string) []string {
	var files []string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, "AGENTS.md")
		claudes := filepath.Join(dir, "CLAUDE.md")
		one, err := os.Stat(file)
		other, _ := os.Stat(claudes)
		text, _ := os.ReadFile(claudes)
		if err == nil && !os.SameFile(one, other) && !strings.Contains(string(text), "@AGENTS.md") {
			files = append(files, file)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			slices.Reverse(files)
			return files
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	// Outside a repository, only the folder's own.
	if len(files) > 0 && filepath.Dir(files[0]) == cwd {
		return files[:1]
	}
	return nil
}

func (c claudeAgent) run(ctx context.Context, t *turn) worker.Result {
	args, err := c.args(t.Worker, t.fresh)
	if err != nil {
		t.complain("%v", err)
		return worker.Result{Reason: err.Error()}
	}
	cmd := exec.Command(c.Program("claude"), args...)
	if t.Light {
		if cmd.Env, err = claudeEnv(); err != nil {
			t.complain("%v", err)
			return worker.Result{Reason: err.Error()}
		}
	}
	reader := &ClaudeReader{Emit: t.emit}
	r := reader.outcome(t.stream(ctx, cmd, syscall.SIGINT, reader.Read), t.Schema != nil)
	if last := len(reader.results) - 1; last >= 0 && reader.results[last].Subtype == "error_max_budget_usd" {
		r.Reason = "reached its budget of $" + t.Budget
	}
	return r
}

// ClaudeReader turns Claude's stream-json into ACP updates.
type ClaudeReader struct {
	Emit    func(acp.Update)
	results []claudeResult
	// The background commands still running, by the id Claude gives them.
	background []acp.Background
	idle       bool
	messages   int
}

type claudeResult struct {
	Subtype    string          `json:"subtype"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	StopReason string          `json:"stop_reason"`
	Structured json.RawMessage `json:"structured_output"`
	Usage      struct {
		Input  int64 `json:"input_tokens"`
		Read   int64 `json:"cache_read_input_tokens"`
		Write  int64 `json:"cache_creation_input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"usage"`
	Denials []struct {
		Tool string `json:"tool_name"`
	} `json:"permission_denials"`
	// Whether no background command ran when it came.
	quiet bool
}

type claudeEvent struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseID     string          `json:"tool_use_id"`
	TaskID        string          `json:"task_id"`
	Status        string          `json:"status"`
	Summary       string          `json:"summary"`
	ToolUseResult json.RawMessage `json:"tool_use_result"`
}

type claudePart struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
	ToolName  string          `json:"tool_name"`
}

// Read takes one line of Claude's output.
func (c *ClaudeReader) Read(line []byte) {
	var event claudeEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	var parts []claudePart
	_ = json.Unmarshal(event.Message.Content, &parts)
	switch event.Type {
	case "assistant":
		c.assistant(parts)
	case "user":
		c.toolResults(parts, event.ToolUseResult)
	case "system":
		if event.Subtype == "task_notification" {
			c.taskEnded(event)
		} else if event.Subtype == "init" && len(c.results) > 0 {
			// A background command's end woke it up again.
			c.idle = false
			c.state("")
		}
	case "result":
		var r claudeResult
		if json.Unmarshal(line, &r) != nil {
			return
		}
		r.quiet = len(c.background) == 0
		c.results = append(c.results, r)
		reason := r.StopReason
		if reason == "" {
			reason = "end_turn"
		}
		c.idle = true
		c.state(reason)
	}
}

func (c *ClaudeReader) state(stopReason string) {
	state := "running"
	if c.idle {
		state = "idle"
	}
	c.Emit(acp.StateUpdate(state, stopReason, c.background))
}

func (c *ClaudeReader) assistant(parts []claudePart) {
	for _, part := range parts {
		c.messages++
		id := "message-" + strconv.Itoa(c.messages)
		switch {
		case part.Type == "text":
			c.Emit(acp.MessageChunk(id, part.Text))
		case part.Type == "thinking" && part.Thinking != "":
			u := acp.MessageChunk(id, part.Thinking)
			u.Kind = "agent_thought_chunk"
			c.Emit(u)
		case part.Type == "tool_use":
			var input map[string]any
			_ = json.Unmarshal(part.Input, &input)
			c.Emit(acp.Update{
				Kind: "tool_call_update", ToolCallID: part.ID, Name: part.Name, Title: acp.ToolTitle(part.Name, input),
				ToolKind: acp.ToolKind(part.Name), Status: "in_progress", RawInput: part.Input,
			})
		}
	}
}

func (c *ClaudeReader) toolResults(parts []claudePart, extra json.RawMessage) {
	for _, part := range parts {
		if part.Type != "tool_result" {
			continue
		}
		text := errorTags.ReplaceAllString(claudeText(part.Content), "")
		u := acp.Update{Kind: "tool_call_update", ToolCallID: part.ToolUseID, Status: "completed", Content: acp.TextContent(text)}
		if part.IsError {
			u.Status = "failed"
		}
		var more struct {
			BackgroundTaskID string `json:"backgroundTaskId"`
		}
		_ = json.Unmarshal(extra, &more)
		if id := more.BackgroundTaskID; id != "" {
			// The call is over, but its command runs on as a terminal of its own.
			u.Content = acp.Raw([]acp.ToolContent{
				{Type: "content", Content: &acp.Block{Type: "text", Text: text}},
				{Type: "terminal", TerminalID: id},
			})
			c.background = append(c.background, acp.Background{Type: "terminal", TerminalID: id})
			c.Emit(acp.Update{Kind: "terminal_update", TerminalID: id})
			c.state("")
		}
		c.Emit(u)
	}
}

var (
	errorTags = regexp.MustCompile(`</?tool_use_error>`)
	exitCode  = regexp.MustCompile(`exit code (\d+)`)
)

func (c *ClaudeReader) taskEnded(event claudeEvent) {
	left := []acp.Background{}
	for _, work := range c.background {
		if work.TerminalID != event.TaskID {
			left = append(left, work)
		}
	}
	if len(left) == len(c.background) {
		return // Not one that outlived its call.
	}
	c.background = left
	exit := &acp.TermExit{}
	if found := exitCode.FindStringSubmatch(event.Summary); found != nil {
		code, _ := strconv.Atoi(found[1])
		exit.ExitCode = &code
	} else if event.Status == "failed" {
		code := 1
		exit.ExitCode = &code
	} else if event.Status != "completed" {
		exit.Signal = "SIGTERM"
	}
	c.Emit(acp.Update{Kind: "terminal_update", TerminalID: event.TaskID, ExitStatus: exit})
	c.state("")
}

// claudeText is a tool result as text: a string, or a list of parts.
func claudeText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []claudePart
	if json.Unmarshal(content, &parts) != nil {
		return string(content)
	}
	var lines []string
	for _, part := range parts {
		switch {
		case part.Type == "text":
			lines = append(lines, part.Text)
		case part.ToolName != "":
			lines = append(lines, "["+part.ToolName+"]")
		default:
			lines = append(lines, "["+part.Type+"]")
		}
	}
	return strings.Join(lines, "\n")
}

// outcome is how the turn ended, from the exit status and the results: one, plus
// another each time a background command's end woke it up again.
func (c *ClaudeReader) outcome(exit string, schema bool) worker.Result {
	var r worker.Result
	if len(c.results) == 0 {
		r.Reason = "no result"
		if exit != "" {
			r.Reason += ", " + exit
		}
		return r
	}
	r.Usage = &acp.Usage{}
	for _, each := range c.results {
		u := each.Usage
		r.Usage.Add(u.Input+u.Read+u.Write, u.Read, u.Output)
		for _, denial := range each.Denials {
			r.Denied = append(r.Denied, denial.Tool)
		}
	}
	last := c.results[len(c.results)-1]
	r.Report, r.Data = last.Result, last.Structured
	switch {
	case last.IsError || exit != "":
		r.Reason = strings.Trim(fmt.Sprintf("%s, %s", last.Subtype, exit), ", ")
		if last.IsError && last.Subtype == "success" && last.Result != "" {
			// Claude reports a refused login or a usage limit this way.
			r.Reason, _, _ = strings.Cut(last.Result, "\n")
		}
	case schema && r.Data == nil:
		r.Reason = noMatch
	default:
		r.OK = true
	}
	if !schema && !last.IsError {
		c.compose(&r)
	}
	return r
}

// compose makes the report of all that was said with nothing left running. Each
// background command's end brings a result, and a late one may say next to nothing,
// while one that comes as something runs only says that it's waiting. Without any
// other, the report stays the last result.
func (c *ClaudeReader) compose(r *worker.Result) {
	var parts []string
	for _, each := range c.results {
		if !each.quiet || each.IsError || strings.TrimSpace(each.Result) == "" {
			continue
		}
		// A question that was answered, or gave way to another, doesn't count.
		r.Last = each.Result
		if !slices.Contains(parts, each.Result) {
			parts = append(parts, each.Result)
		}
	}
	if parts != nil {
		r.Report = strings.Join(parts, "\n\n")
	}
}
