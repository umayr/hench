// hench runs headless coding agents in the background, with a pane to watch each.
//
//	hench start parser --model haiku --cwd ~/Code/app/.worktree/parser < brief.md
//	hench wait parser --for 30m
//	hench report parser
//	hench resume parser <<< 'The empty-input test is missing. Add it.'
//
// Each start or resume is one turn, run by a `hench _run` process of its own that
// writes an ACP log and a result file. Everything else only reads those, so closing a
// pane doesn't touch the worker.
package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	"github.com/charmbracelet/x/term"
	"github.com/pelletier/go-toml/v2"
)

// version is set by who builds a release. Go knows it for one that go install fetched.
var version string

func init() {
	if version != "" {
		return
	}
	version = "dev"
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		version = strings.TrimPrefix(info.Main.Version, "v")
	}
}

//go:embed SKILL.md
var skill string

type usageError string

func (e usageError) Error() string { return string(e) }

// exitError ends hench with a status, having said all there is to say.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

const (
	exitFailed  = 1
	exitUsage   = 2
	exitAsking  = 3
	exitRunning = 124 // As timeout(1) does.
)

type cli struct {
	Start  startCmd  `cmd:"" help:"Start a worker on the brief on standard input."`
	Wait   waitCmd   `cmd:"" help:"Wait for a worker's turn to end. Exits with 0 when it finished, 1 when it failed, 3 when it needs an answer, 124 when it's still running."`
	Status statusCmd `cmd:"" help:"Say in a few lines what workers are doing: tool calls, the current one, the last message."`
	Report reportCmd `cmd:"" help:"Print a worker's last message, or its JSON when it has a schema."`
	Resume resumeCmd `cmd:"" help:"Send a worker whose turn ended the message on standard input, such as the answer to its question."`
	Attach attachCmd `cmd:"" help:"Watch a worker in this terminal."`
	Stop   stopCmd   `cmd:"" help:"Stop a worker. It can still be resumed."`
	List   listCmd   `cmd:"" help:"List the workers."`
	Browse browseCmd `cmd:"" help:"Look through the workers and their transcripts. In a terminal, hench alone does this too."`
	Rm     rmCmd     `cmd:"" help:"Delete workers that aren't running, with their logs and reports."`
	Heavy  heavyCmd  `cmd:"" help:"Run a command that needs much of the machine, such as a build or tests, once few enough of them run."`
	Config configCmd `cmd:"" help:"Print the settings, as the file to change them in."`
	Skill  skillCmd  `cmd:"" help:"Print the guide for agents."`

	Run  runCmd  `cmd:"" name:"_run" hidden:""`
	View viewCmd `cmd:"" name:"_view" hidden:""`

	Version kong.VersionFlag `help:"Print the version."`
}

type startCmd struct {
	Name     string `arg:"" help:"A name for the worker: letters, digits, - or _."`
	Agent    string `help:"claude, pi, or one from the settings."`
	Model    string `help:"The agent's model. Claude's is sonnet unless given."`
	Effort   string `help:"How hard the model thinks, where the agent has a setting for it."`
	Cwd      string `default:"." help:"The folder to work in."`
	Light    *bool  `negatable:"" help:"Leave out your hooks, plugins, skills and MCP servers, for a much shorter prompt."`
	Schema   string `help:"A file with the JSON Schema the report must match."`
	Worktree bool   `help:"Give it a git worktree and branch of its own, by its name, from the commit --cwd is on."`
	Limit    string `placeholder:"DURATION" help:"Stop a turn that takes longer than this, such as 30m or 2h. It can still be resumed."`
	NoPane   bool   `help:"Open no pane."`
}

func (s startCmd) Run(c *config) error {
	dir, err := workerDir(s.Name)
	if err != nil {
		return err
	}
	name := s.Agent
	if name == "" {
		name = c.Agent
	}
	a, err := c.agent(name)
	if err != nil {
		return err
	}
	cwd, err := filepath.Abs(expandHome(s.Cwd))
	if err != nil {
		return err
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a folder", cwd)
	}
	settings := c.Agents[name]
	w := &worker{
		Name: s.Name, Agent: name, Model: s.Model, Effort: s.Effort, Cwd: cwd,
		Light: settings.Light, Session: uuid(), Turn: 1, dir: dir,
	}
	if s.Light != nil {
		w.Light = *s.Light
	}
	if w.Model == "" {
		w.Model = settings.Model
	}
	if w.Effort == "" {
		w.Effort = settings.Effort
	}
	if err := a.prepare(w); err != nil {
		return err
	}
	if err := w.setLimit(s.Limit); err != nil {
		return err
	}
	if s.Schema != "" {
		if err := readJSON(s.Schema, &w.Schema); err != nil {
			return err
		}
		if _, err := compileSchema(w.Schema); err != nil {
			return err
		}
	}
	brief, err := readInput()
	if err != nil {
		return err
	}
	if err := c.prune(); err != nil {
		return err
	}
	if err := os.MkdirAll(stateRoot(), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists: resume it, remove it, or pick another name", s.Name)
	} else if err != nil {
		return err
	}
	err = os.WriteFile(w.files(1).brief, brief, 0o600)
	if err == nil && s.Worktree {
		err = w.addWorktree(c.Worktrees)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	return begin(w, c, s.NoPane)
}

// setLimit is how long each turn from now on may take. 0 is no limit.
func (w *worker) setLimit(limit string) error {
	if limit == "" {
		return nil
	}
	allowed, err := parseDuration(limit)
	if err != nil {
		return usageError("--limit: " + err.Error())
	}
	w.Limit = limit
	if allowed == 0 {
		w.Limit = ""
	}
	return nil
}

// begin launches the worker's turn, opens its pane and says what was started.
func begin(w *worker, c *config, noPane bool) error {
	if err := w.launch(); err != nil {
		return err
	}
	pane := ""
	if !noPane {
		var err error
		if pane, err = c.openPane(w); err != nil {
			fmt.Fprintf(os.Stderr, "hench: could not open a pane, but %s is running: %v\n", w.Name, err)
		}
	}
	return printJSON(map[string]any{"name": w.Name, "turn": w.Turn, "pane": pane, "dir": w.dir, "cwd": w.Cwd})
}

type resumeCmd struct {
	Name   string `arg:""`
	Model  string `help:"Go on with another model. The effort is then its usual one, unless given."`
	Effort string `help:"Go on with another effort."`
	Limit  string `placeholder:"DURATION" help:"Change how long a turn may take. 0 is no limit."`
	NoPane bool   `help:"Open no pane."`
}

func (r resumeCmd) Run(c *config) error {
	w, err := loadWorker(r.Name)
	if err != nil {
		return err
	}
	// Two processes on one session would both write to it.
	if busy, err := w.busy(); err != nil {
		return err
	} else if busy {
		return fmt.Errorf("%s is still running", w.Name)
	}
	if r.Model != "" {
		w.Model, w.Effort = r.Model, c.Agents[w.Agent].Effort
	}
	if r.Effort != "" {
		w.Effort = r.Effort
	}
	if r.Model != "" || r.Effort != "" {
		a, err := c.agent(w.Agent)
		if err != nil {
			return err
		}
		if err := a.prepare(w); err != nil {
			return err
		}
	}
	if err := w.setLimit(r.Limit); err != nil {
		return err
	}
	message, err := readInput()
	if err != nil {
		return err
	}
	w.Turn++
	// Creating the brief claims the turn: of two resumes at once, one gets it.
	name := w.files(w.Turn).brief
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is being resumed by someone else (if not, delete %s)", w.Name, name)
	} else if err != nil {
		return err
	}
	_, err = file.Write(message)
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(name)) // Or it would count as claimed.
	}
	return begin(w, c, r.NoPane)
}

// described is a worker's turn as --json prints it.
type described struct {
	Name string `json:"name"`
	Turn int    `json:"turn"`
	result
	Agent string `json:"agent"`
	Model string `json:"model"`
	Cwd   string `json:"cwd"`
	Log   string `json:"log"`
}

func describe(w *worker, r result) described {
	return described{w.Name, w.Turn, r, w.Agent, w.Model, w.Cwd, w.files(w.Turn).log}
}

func status(r result) error {
	switch {
	case r.State == "running":
		return exitError(exitRunning)
	case r.State == "asking":
		return exitError(exitAsking)
	case !r.OK:
		return exitError(exitFailed)
	}
	return nil
}

type waitCmd struct {
	Names []string `arg:"" name:"name"`
	Any   bool     `help:"Return as soon as one of them has ended."`
	For   string   `placeholder:"DURATION" help:"Give up after this long, such as 30s, 10m or 1h30m."`
	JSON  bool     `help:"Print the result as JSON: a list when there are several workers."`
}

func (c waitCmd) Run() error {
	limit := time.Duration(-1)
	if c.For != "" {
		var err error
		if limit, err = parseDuration(c.For); err != nil {
			return usageError("--for: " + err.Error())
		}
	}
	var all []*worker
	for _, name := range c.Names {
		w, err := loadWorker(name)
		if err != nil {
			return err
		}
		all = append(all, w)
	}
	results, err := settle(all, limit, c.Any)
	if err != nil {
		return err
	}
	var list []described
	var worst error
	for i, r := range results {
		// Those still running aren't news when any will do.
		if r.State == "running" && c.Any && slices.ContainsFunc(results, result.ended) {
			continue
		}
		list = append(list, describe(all[i], r))
		// Still running outweighs failed, which outweighs a question.
		if err := status(r); err != nil && worst != exitError(exitRunning) && (worst == nil || err != exitError(exitAsking)) {
			worst = err
		}
	}
	switch {
	case c.JSON && len(all) == 1:
		err = printJSON(list[0])
	case c.JSON:
		err = printJSON(list)
	default:
		for _, d := range list {
			fmt.Printf("%s: %s\n", d.Name, d.Reason)
			if d.Question != "" {
				fmt.Println(d.Question)
			}
		}
	}
	if err != nil {
		return err
	}
	return worst
}

type statusCmd struct {
	Names []string `arg:"" optional:"" name:"name" help:"The workers. All that are running, unless given."`
	JSON  bool     `help:"Print it as JSON, one line per worker."`
}

func (c statusCmd) Run() error {
	var chosen []*worker
	for _, name := range c.Names {
		w, err := loadWorker(name)
		if err != nil {
			return err
		}
		chosen = append(chosen, w)
	}
	if len(c.Names) == 0 {
		all, err := allWorkers()
		if err != nil {
			return err
		}
		for _, w := range all {
			if r, err := w.status(w.Turn); err != nil {
				return err
			} else if r.State == "running" {
				chosen = append(chosen, w)
			}
		}
		if len(chosen) == 0 {
			fmt.Fprintln(os.Stderr, "hench: no worker is running")
		}
	}
	for _, w := range chosen {
		p, err := w.progress()
		if err != nil {
			return err
		}
		if !c.JSON {
			fmt.Println(p)
		} else if err := printJSON(p); err != nil {
			return err
		}
	}
	return nil
}

type reportCmd struct {
	Name string `arg:""`
	JSON bool   `help:"Print the result as JSON."`
}

func (c reportCmd) Run() error {
	w, err := loadWorker(c.Name)
	if err != nil {
		return err
	}
	r, err := w.status(w.Turn)
	if err != nil {
		return err
	}
	say := func(format string, args ...any) { fmt.Fprintf(os.Stderr, "hench: "+format+"\n", args...) }
	if c.JSON {
		if err := printJSON(describe(w, r)); err != nil {
			return err
		}
		return status(r)
	}
	log := w.files(w.Turn).log
	if r.State == "running" {
		say("%s is still running; log: %s", w.Name, log)
		return status(r)
	}
	if r.Data != nil {
		data, _ := json.MarshalIndent(r.Data, "", "  ")
		fmt.Println(string(data))
	} else if r.Report != "" {
		fmt.Println(r.Report)
	}
	if len(r.Denied) > 0 {
		say("denied tool calls: %s", strings.Join(r.Denied, ", "))
	}
	if r.State == "asking" {
		say("%s needs an answer; give it with: hench resume %[1]s", w.Name)
	} else if !r.OK {
		say("%s failed (%s); log: %s", w.Name, r.Reason, log)
	}
	return status(r)
}

type attachCmd struct {
	Name string `arg:""`
}

func (a attachCmd) Run(c *config) error {
	w, err := loadWorker(a.Name)
	if err != nil {
		return err
	}
	return view(w, 1, w.Turn, c)
}

type stopCmd struct {
	Name string `arg:""`
}

func (s stopCmd) Run() error {
	w, err := loadWorker(s.Name)
	if err != nil {
		return err
	}
	r, err := w.status(w.Turn)
	if busy, failed := w.busy(); err == nil && failed == nil && busy {
		r, err = w.interrupt()
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", w.Name, r.Reason)
	return nil
}

type listCmd struct {
	JSON bool `help:"Print them as JSON."`
}

func (l listCmd) Run() error {
	all, err := allWorkers()
	if err != nil {
		return err
	}
	list := []described{}
	for _, w := range all {
		r, err := w.status(w.Turn)
		if err != nil {
			return err
		}
		list = append(list, describe(w, r))
	}
	if l.JSON {
		return printJSON(list)
	}
	for _, d := range list {
		fmt.Printf("%-24s  %-9s  turn %d  %s  %s  %s\n", d.Name, d.State, d.Turn, d.Agent, d.Model, d.Cwd)
	}
	return nil
}

type rmCmd struct {
	Names        []string `arg:"" name:"name"`
	KeepWorktree bool     `help:"Leave the folder and branch that --worktree made."`
	Ignored      bool     `help:"Delete files that git ignores in that folder too, such as installed packages."`
}

func (c rmCmd) Run(settings *config) error {
	var all []*worker
	for _, name := range c.Names {
		w, err := loadWorker(name)
		if err != nil {
			return err
		}
		if busy, err := w.busy(); err != nil {
			return err
		} else if busy {
			return fmt.Errorf("%s is still running; nothing was deleted", name)
		}
		all = append(all, w)
	}
	for _, w := range all {
		if !c.KeepWorktree {
			left, err := w.unsaved(c.Ignored, all)
			switch {
			case errors.Is(err, errIgnored):
				return fmt.Errorf("%s has %s; nothing was deleted. Copy what's needed, then use --ignored to delete them", w.Name, left)
			case err != nil:
				return err
			case left != "":
				return fmt.Errorf("%s has %s; nothing was deleted. Merge or push it, or use --keep-worktree", w.Name, left)
			}
		}
	}
	for _, w := range all {
		if !c.KeepWorktree {
			if err := w.removeWorktree(); err != nil {
				return err
			}
		}
		if err := settings.remove(w); err != nil {
			return err
		}
		fmt.Printf("%s: deleted\n", w.Name)
	}
	return nil
}

type configCmd struct{}

func (configCmd) Run(c *config) error {
	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	fmt.Printf("# %s\n\n%s", configFile(), data)
	return nil
}

type skillCmd struct{}

func (skillCmd) Run() error {
	fmt.Print(skill)
	return nil
}

type runCmd struct {
	Dir  string `arg:""`
	Turn int    `arg:""`
}

func (r runCmd) Run() error { return superviseTurn(r.Dir, r.Turn) }

type viewCmd runCmd

func (v viewCmd) Run(c *config) error {
	w, err := readWorker(v.Dir)
	if err != nil {
		return err
	}
	return view(w, v.Turn, v.Turn, c)
}

func readInput() ([]byte, error) {
	const missing = "give the brief or message on standard input"
	if term.IsTerminal(os.Stdin.Fd()) {
		return nil, errors.New(missing)
	}
	text, err := io.ReadAll(os.Stdin)
	if err == nil && strings.TrimSpace(string(text)) == "" {
		err = errors.New(missing)
	}
	return text, err
}

func printJSON(value any) error {
	data, err := json.Marshal(value)
	if err == nil {
		fmt.Println(string(data))
	}
	return err
}

// uuid is a random one, version 4: Claude takes no other session ids.
func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // It never fails.
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func main() { os.Exit(hench(os.Args[1:])) }

func hench(args []string) int {
	parser := kong.Must(&cli{}, kong.Name("hench"),
		kong.Description("Run headless coding agents in the background, with a pane to watch each."),
		kong.Vars{"version": version}, kong.ConfigureHelp(kong.HelpOptions{Compact: true}))
	if len(args) == 0 {
		args = []string{"--help"}
		if onTerminal() {
			args = []string{"browse"}
		}
	}
	ctx, err := parser.Parse(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hench: %v\nSee hench --help.\n", err)
		return exitUsage
	}
	c := defaultConfig()
	switch command, _, _ := strings.Cut(ctx.Command(), " "); command {
	case "start", "resume", "attach", "browse", "rm", "config", "heavy", "_view":
		// Only what needs the settings stops when they're wrong.
		if c, err = loadConfig(); err != nil {
			fmt.Fprintf(os.Stderr, "hench: %v\n", err)
			return exitFailed
		}
	}
	err = ctx.Run(c)
	var exit exitError
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return int(exit)
	case errors.As(err, &usage):
		fmt.Fprintf(os.Stderr, "hench: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(os.Stderr, "hench: %v\n", err)
	return exitFailed
}
