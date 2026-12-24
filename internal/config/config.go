// Package config reads the user's settings.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/umayr/hench/internal/disk"
)

// Config is the user's settings file. Only that file is read, never one from a
// project: a repository could otherwise choose what runs here.
type Config struct {
	Worktrees string           `toml:"worktrees" comment:"Where --worktree makes a worker's folder, from the top of the repository."`
	Agent     string           `toml:"agent" comment:"The agent when --agent isn't given."`
	KeepLogs  string           `toml:"keep_logs" comment:"Delete workers that ended longer ago than this, such as \"14d\". Empty keeps all."`
	History   string           `toml:"history" comment:"Keep the briefs, transcripts and reports of deleted workers for this long, such as \"30d\". Empty keeps none."`
	OnFinish  string           `toml:"on_finish" comment:"A shell command for when a turn ends. It gets HENCH_NAME, HENCH_STATE, HENCH_REASON, HENCH_CWD and HENCH_DIR."`
	Heavy     int              `toml:"heavy" comment:"How many commands under \"hench heavy\" run at once, in all sessions together. Workers are told to run builds\nand tests with it. 0 is no limit, and tells them nothing."`
	Pane      Pane             `toml:"pane"`
	View      View             `toml:"view"`
	Tools     Tools            `toml:"tools"`
	Agents    map[string]Agent `toml:"agents"`
}

// Pane is how views of workers are opened and closed.
type Pane struct {
	Open  string `toml:"open" comment:"\"auto\" uses the command below for the terminal it's started in. Or give one\nshell command for everywhere, or \"\" for no pane."`
	Rex   string `toml:"rex" comment:"Shell commands that open a pane: {view} is what to run in it, {name} the worker and {cwd} its folder."`
	Herdr string `toml:"herdr"`
	Tmux  string `toml:"tmux"`

	CloseAfter string `toml:"close_after" comment:"Close a view this long after its turn finished or was followed by another, and nobody touched it.\nOne that failed or waits for an answer stays. Empty closes none."`
}

// View is how transcripts and the list look.
type View struct {
	SpinnerMS int    `toml:"spinner_ms"`
	Running   string `toml:"running" comment:"Colours, as \"#rrggbb\". The background of a row follows its colour."`
	OK        string `toml:"ok"`
	Failed    string `toml:"failed"`
	Mixed     string `toml:"mixed" comment:"Steps where only some calls failed, and a worker that needs an answer."`

	Background string `toml:"background" comment:"What the colours above tint, and the background of briefs and footers. In a light terminal, make this light\nand the text dark."`
	Text       string `toml:"text" comment:"The text on any of those backgrounds."`
}

// Tools are the programs that views hand the terminal to.
type Tools struct {
	Git    string `toml:"git" comment:"What shows a worker's changes, run in its folder: \"lazygit\", \"tig\" or any shell command. \"auto\" is the\nfirst of those two that's installed."`
	Search string `toml:"search" comment:"What picks a line when you search transcripts. It gets lines of an id, a tab and the text, and prints the\none that was chosen."`
}

// Agent is one kind of agent's settings.
type Agent struct {
	Command    string         `toml:"command,omitempty" comment:"The program, when it isn't the agent's usual one."`
	Model      string         `toml:"model,omitempty"`
	Effort     string         `toml:"effort,omitempty"`
	Light      bool           `toml:"light,omitempty"`
	App        string         `toml:"app,omitempty" comment:"What terminals are told is running, which Rex picks the icon by. The agent's name unless set."`
	Profiles   string         `toml:"profiles,omitempty" comment:"Pi: a file of worker profiles, which are then the only models."`
	ACP        string         `toml:"acp,omitempty" comment:"Any other agent: the shell command that starts it speaking ACP."`
	Options    map[string]any `toml:"options,omitempty" comment:"ACP: the agent's own session options to set."`
	Tools      []string       `toml:"tools,omitempty" comment:"Claude: its only built-in tools, instead of hench's choice. [\"default\"] gives it all."`
	Background string         `toml:"background_limit,omitempty" comment:"ACP: end a turn that goes on only for something left in the background after this long. 1h unless set."`
	Allow      bool           `toml:"allow,omitempty" comment:"ACP: grant what the agent asks permission for, instead of refusing."`
}

// UnknownAgent is the error for an agent that's neither built in nor in the settings.
func (c *Config) UnknownAgent(name string) error {
	names := []string{"claude", "pi"}
	for name := range c.Agents {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return fmt.Errorf("%s is not one of: %s (add others to %s)", name, strings.Join(names, ", "), File())
}

// DefaultBackground is what the default colours were tuned on.
const DefaultBackground = "#21222c"

var colourCode = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Default is the settings without a file.
func Default() *Config {
	return &Config{
		Agent: "claude", Worktrees: ".worktree", Heavy: 2,
		// Each opens beside the lead's pane and leaves the focus there.
		Pane: Pane{
			Open:  "auto",
			Rex:   `rex run -b "$REX_BLOCK" --split=right --focus=false --json --label {name} --cwd {cwd} -- {view}`,
			Herdr: `hc run --bg --rm --json --no-notify --parent "$HC_TERMINAL_ID" --cwd {cwd} --label workbench.title={name} -- {view}`,
			Tmux:  `tmux split-window -h -d -P -F '#{pane_id}' -c {cwd} {view}`,

			CloseAfter: "1h",
		},
		View: View{
			SpinnerMS: 80, Running: "#bd93f9", OK: "#50fa7b", Failed: "#ff5555", Mixed: "#ffb86c",
			Background: DefaultBackground, Text: "#f8f8f2",
		},
		// The preview has the whole of a long line. The last two undo what FZF_DEFAULT_OPTS
		// may say for lists of files.
		Tools: Tools{Git: "auto", Search: `fzf --delimiter '\t' --with-nth 2.. --exact --no-sort --layout reverse --preview 'printf %s {2..}' --preview-window down:4:wrap --height 100% --no-multi`},
	}
}

// File is where the settings are.
func File() string {
	return filepath.Join(disk.XDG("XDG_CONFIG_HOME", ".config"), "hench/config.toml")
}

// Load reads the settings, and fails when any of them can't be right.
func Load() (*Config, error) {
	c := Default()
	data, err := os.ReadFile(File())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	} else if err != nil {
		return c, err
	}
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(c); err != nil {
		var strict *toml.StrictMissingError
		var syntax *toml.DecodeError
		if errors.As(err, &strict) {
			return c, fmt.Errorf("%s has settings hench doesn't know:\n%s", File(), strict.String())
		} else if errors.As(err, &syntax) {
			return c, fmt.Errorf("%s:\n%s", File(), syntax.String())
		}
		return c, fmt.Errorf("%s: %w", File(), err)
	}
	return c, c.check()
}

func (c *Config) check() error {
	if _, err := ParseDuration(c.KeepLogs); c.KeepLogs != "" && err != nil {
		return fmt.Errorf("%s: keep_logs: %w", File(), err)
	}
	if _, err := ParseDuration(c.History); c.History != "" && err != nil {
		return fmt.Errorf("%s: history: %w", File(), err)
	}
	if _, err := ParseDuration(c.Pane.CloseAfter); c.Pane.CloseAfter != "" && err != nil {
		return fmt.Errorf("%s: pane.close_after: %w", File(), err)
	}
	for _, colour := range []string{c.View.Running, c.View.OK, c.View.Failed, c.View.Mixed, c.View.Background, c.View.Text} {
		if !colourCode.MatchString(colour) {
			return fmt.Errorf("%s: %q is not a colour like #bd93f9", File(), colour)
		}
	}
	if c.Heavy < 0 {
		return fmt.Errorf("%s: heavy must not be negative", File())
	}
	if c.View.SpinnerMS < 20 {
		return fmt.Errorf("%s: spinner_ms must be at least 20", File())
	}
	for name, a := range c.Agents {
		if _, err := ParseDuration(a.Background); a.Background != "" && err != nil {
			return fmt.Errorf("%s: agents.%s: background_limit: %w", File(), name, err)
		}
		if a.App != "" && !appID.MatchString(a.App) {
			return fmt.Errorf("%s: agents.%s: app: %q is not a name like claude-code", File(), name, a.App)
		}
		if name != "claude" && name != "pi" && a.ACP == "" {
			return fmt.Errorf("%s: agents.%s needs acp, the command that starts it", File(), name)
		}
	}
	if c.Agent != "claude" && c.Agent != "pi" && c.Agents[c.Agent].ACP == "" {
		return c.UnknownAgent(c.Agent)
	}
	return nil
}

// appID is what the Program Status Protocol allows as a program's name.
var appID = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)

// App is what a view tells its terminal is running: the agent, by the name it goes by there.
func (c *Config) App(agent string) string {
	if set := c.Agents[agent].App; set != "" {
		return set
	} else if agent == "claude" {
		return "claude-code"
	}
	return agent
}

// Program is what runs the agent: its usual one unless set.
func (a Agent) Program(usual string) string {
	if a.Command != "" {
		return disk.ExpandHome(a.Command)
	}
	return usual
}

var days = regexp.MustCompile(`^(\d+)d$`)

// ParseDuration reads Go's durations, such as 1h30m, and days, such as 14d.
func ParseDuration(text string) (time.Duration, error) {
	d, err := time.ParseDuration(text)
	if found := days.FindStringSubmatch(text); found != nil {
		d, err = time.ParseDuration(found[1] + "h")
		d *= 24
	}
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s is not a duration like 30s, 10m, 1h30m or 14d", text)
	}
	return d, nil
}
