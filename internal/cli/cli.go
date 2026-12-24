package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/alecthomas/kong"
	"github.com/charmbracelet/x/term"
	"github.com/pelletier/go-toml/v2"
	"github.com/umayr/hench/internal/agent"
	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/tui"
	"github.com/umayr/hench/internal/worker"
)

type usageError string

func (e usageError) Error() string { return string(e) }

// exitError ends hench with a status, having said all there is to say.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

const (
	ExitFailed  = 1
	ExitUsage   = 2
	ExitAsking  = 3
	ExitRunning = 124 // As timeout(1) does.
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

// Build is what the program itself knows about this build.
type Build struct{ Version, Skill string }

// Run runs hench with its arguments and gives its exit status.
func Run(args []string, b Build) int {
	parser := kong.Must(&cli{}, kong.Name("hench"),
		kong.Description("Run headless coding agents in the background, with a pane to watch each."),
		kong.Vars{"version": b.Version}, kong.ConfigureHelp(kong.HelpOptions{Compact: true}))
	if len(args) == 0 {
		args = []string{"--help"}
		if tui.OnTerminal() {
			args = []string{"browse"}
		}
	}
	ctx, err := parser.Parse(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hench: %v\nSee hench --help.\n", err)
		return ExitUsage
	}
	c := config.Default()
	switch command, _, _ := strings.Cut(ctx.Command(), " "); command {
	case "start", "resume", "attach", "browse", "rm", "config", "heavy", "_view":
		// Only what needs the settings stops when they're wrong.
		if c, err = config.Load(); err != nil {
			fmt.Fprintf(os.Stderr, "hench: %v\n", err)
			return ExitFailed
		}
	}
	err = ctx.Run(c, b)
	var exit exitError
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return int(exit)
	case errors.As(err, &usage), errors.Is(err, worker.ErrInvalidName):
		fmt.Fprintf(os.Stderr, "hench: %v\n", err)
		return ExitUsage
	}
	fmt.Fprintf(os.Stderr, "hench: %v\n", err)
	return ExitFailed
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

type configCmd struct{}

func (configCmd) Run(c *config.Config) error {
	data, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	fmt.Printf("# %s\n\n%s", config.File(), data)
	return nil
}

type skillCmd struct{}

func (skillCmd) Run(b Build) error {
	fmt.Print(b.Skill)
	return nil
}

type runCmd struct {
	Dir  string `arg:""`
	Turn int    `arg:""`
}

func (r runCmd) Run(b Build) error { return agent.Supervise(r.Dir, r.Turn, b.Version) }

type viewCmd runCmd

func (v viewCmd) Run(c *config.Config) error {
	w, err := worker.Read(v.Dir)
	if err != nil {
		return err
	}
	return tui.Show(w, v.Turn, v.Turn, c)
}
