package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// config is the user's settings file. Only that file is read, never one from a
// project: a repository could otherwise choose what runs here.
type config struct {
	Worktrees string                 `toml:"worktrees" comment:"Where --worktree makes a worker's folder, from the top of the repository."`
	Agent     string                 `toml:"agent" comment:"The agent when --agent isn't given."`
	KeepLogs  string                 `toml:"keep_logs" comment:"Delete workers that ended longer ago than this, such as \"14d\". Empty keeps all."`
	History   string                 `toml:"history" comment:"Keep the briefs, transcripts and reports of deleted workers for this long, such as \"30d\". Empty keeps none."`
	OnFinish  string                 `toml:"on_finish" comment:"A shell command for when a turn ends. It gets HENCH_NAME, HENCH_STATE, HENCH_REASON, HENCH_CWD and HENCH_DIR."`
	Heavy     int                    `toml:"heavy" comment:"How many commands under \"hench heavy\" run at once, in all sessions together. Workers are told to run builds\nand tests with it. 0 is no limit, and tells them nothing."`
	Pane      paneConfig             `toml:"pane"`
	View      viewConfig             `toml:"view"`
	Tools     toolsConfig            `toml:"tools"`
	Agents    map[string]agentConfig `toml:"agents"`
}

type paneConfig struct {
	Open  string `toml:"open" comment:"\"auto\" uses the command below for the terminal it's started in. Or give one\nshell command for everywhere, or \"\" for no pane."`
	Rex   string `toml:"rex" comment:"Shell commands that open a pane: {view} is what to run in it, {name} the worker and {cwd} its folder."`
	Herdr string `toml:"herdr"`
	Tmux  string `toml:"tmux"`

	CloseAfter string `toml:"close_after" comment:"Close a view this long after its turn finished or was followed by another, and nobody touched it.\nOne that failed or waits for an answer stays. Empty closes none."`
}

type viewConfig struct {
	SpinnerMS int    `toml:"spinner_ms"`
	Running   string `toml:"running" comment:"Colours, as \"#rrggbb\". The background of a row follows its colour."`
	OK        string `toml:"ok"`
	Failed    string `toml:"failed"`
	Mixed     string `toml:"mixed" comment:"Steps where only some calls failed, and a worker that needs an answer."`

	Background string `toml:"background" comment:"What the colours above tint, and the background of briefs and footers. In a light terminal, make this light\nand the text dark."`
	Text       string `toml:"text" comment:"The text on any of those backgrounds."`
}

type toolsConfig struct {
	Git    string `toml:"git" comment:"What shows a worker's changes, run in its folder: \"lazygit\", \"tig\" or any shell command. \"auto\" is the\nfirst of those two that's installed."`
	Search string `toml:"search" comment:"What picks a line when you search transcripts. It gets lines of an id, a tab and the text, and prints the\none that was chosen."`
}

type agentConfig struct {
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

func defaultConfig() *config {
	return &config{
		Agent: "claude", Worktrees: ".worktree", Heavy: 2,
		// Each opens beside the lead's pane and leaves the focus there.
		Pane: paneConfig{
			Open:  "auto",
			Rex:   `rex run -b "$REX_BLOCK" --split=right --focus=false --json --label {name} --cwd {cwd} -- {view}`,
			Herdr: `hc run --bg --rm --json --no-notify --parent "$HC_TERMINAL_ID" --cwd {cwd} --label workbench.title={name} -- {view}`,
			Tmux:  `tmux split-window -h -d -P -F '#{pane_id}' -c {cwd} {view}`,

			CloseAfter: "1h",
		},
		View: viewConfig{
			SpinnerMS: 80, Running: "#bd93f9", OK: "#50fa7b", Failed: "#ff5555", Mixed: "#ffb86c",
			Background: defaultBackground, Text: "#f8f8f2",
		},
		// The preview has the whole of a long line. The last two undo what FZF_DEFAULT_OPTS
		// may say for lists of files.
		Tools: toolsConfig{Git: "auto", Search: `fzf --delimiter '\t' --with-nth 2.. --exact --no-sort --layout reverse --preview 'printf %s {2..}' --preview-window down:4:wrap --height 100% --no-multi`},
	}
}

func configFile() string {
	return filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "hench/config.toml")
}

func loadConfig() (*config, error) {
	c := defaultConfig()
	data, err := os.ReadFile(configFile())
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
			return c, fmt.Errorf("%s has settings hench doesn't know:\n%s", configFile(), strict.String())
		} else if errors.As(err, &syntax) {
			return c, fmt.Errorf("%s:\n%s", configFile(), syntax.String())
		}
		return c, fmt.Errorf("%s: %w", configFile(), err)
	}
	return c, c.check()
}

func (c *config) check() error {
	if _, err := parseDuration(c.KeepLogs); c.KeepLogs != "" && err != nil {
		return fmt.Errorf("%s: keep_logs: %w", configFile(), err)
	}
	if _, err := parseDuration(c.History); c.History != "" && err != nil {
		return fmt.Errorf("%s: history: %w", configFile(), err)
	}
	if _, err := parseDuration(c.Pane.CloseAfter); c.Pane.CloseAfter != "" && err != nil {
		return fmt.Errorf("%s: pane.close_after: %w", configFile(), err)
	}
	for _, colour := range []string{c.View.Running, c.View.OK, c.View.Failed, c.View.Mixed, c.View.Background, c.View.Text} {
		if !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(colour) {
			return fmt.Errorf("%s: %q is not a colour like #bd93f9", configFile(), colour)
		}
	}
	if c.Heavy < 0 {
		return fmt.Errorf("%s: heavy must not be negative", configFile())
	}
	if c.View.SpinnerMS < 20 {
		return fmt.Errorf("%s: spinner_ms must be at least 20", configFile())
	}
	for name, a := range c.Agents {
		if _, err := parseDuration(a.Background); a.Background != "" && err != nil {
			return fmt.Errorf("%s: agents.%s: background_limit: %w", configFile(), name, err)
		}
		if a.App != "" && !appID.MatchString(a.App) {
			return fmt.Errorf("%s: agents.%s: app: %q is not a name like claude-code", configFile(), name, a.App)
		}
		if name != "claude" && name != "pi" && a.ACP == "" {
			return fmt.Errorf("%s: agents.%s needs acp, the command that starts it", configFile(), name)
		}
	}
	_, err := c.agent(c.Agent)
	return err
}

func (c *config) agent(name string) (agent, error) {
	settings := c.Agents[name]
	switch {
	case settings.ACP != "":
		return acpAgent{settings}, nil
	case name == "claude":
		return claudeAgent{settings}, nil
	case name == "pi":
		return piAgent{settings}, nil
	}
	names := []string{"claude", "pi"}
	for name := range c.Agents {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return nil, fmt.Errorf("%s is not one of: %s (add others to %s)", name, strings.Join(names, ", "), configFile())
}

// appID is what the Program Status Protocol allows as a program's name.
var appID = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)

// app is what a view tells its terminal is running: the agent, by the name it goes by there.
func (c *config) app(agent string) string {
	if set := c.Agents[agent].App; set != "" {
		return set
	} else if agent == "claude" {
		return "claude-code"
	}
	return agent
}

func (a agentConfig) program(usual string) string {
	if a.Command != "" {
		return expandHome(a.Command)
	}
	return usual
}

// finished runs the user's on_finish command.
func (c *config) finished(w *worker, r result) error {
	if c.OnFinish == "" {
		return nil
	}
	cmd := exec.Command("/bin/sh", "-c", c.OnFinish)
	cmd.Dir = w.dir
	cmd.Env = append(os.Environ(), "HENCH_NAME="+w.Name, "HENCH_STATE="+r.State,
		"HENCH_REASON="+r.Reason, "HENCH_CWD="+w.Cwd, "HENCH_DIR="+w.dir)
	return cmd.Run()
}

// prune deletes workers that ended longer ago than keep_logs, and what's too old for the
// history.
func (c *config) prune() error {
	if err := c.pruneHistory(); err != nil {
		return err
	}
	if c.KeepLogs == "" {
		return nil
	}
	keep, err := parseDuration(c.KeepLogs)
	if err != nil {
		return err
	}
	all, err := allWorkers()
	if err != nil {
		return err
	}
	for _, w := range all {
		ended, err := os.Stat(w.files(w.Turn).result)
		if errors.Is(err, fs.ErrNotExist) {
			// It was lost, unless it's still running.
			if busy, failed := w.busy(); failed == nil && !busy {
				ended, err = os.Stat(w.files(w.Turn).log)
			}
		}
		// One with a worktree of its own goes only when asked: there may be work in it.
		if err == nil && w.Worktree == "" && time.Since(ended.ModTime()) > keep {
			if err := c.remove(w); err != nil {
				return err
			}
		}
	}
	return nil
}

var days = regexp.MustCompile(`^(\d+)d$`)

// parseDuration reads Go's durations, such as 1h30m, and days, such as 14d.
func parseDuration(text string) (time.Duration, error) {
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

func expandHome(path string) string {
	if rest, found := strings.CutPrefix(path, "~/"); found {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return path
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
