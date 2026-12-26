<img src="icon.svg" width="96" alt="">

# hench

`hench` runs headless coding agents in the background, with a pane to watch each. It is one program: it needs only the agents you use.

![The list of workers: one that needs an answer gets a reply and finishes, its changes open in lazygit, and a search finds a line in another's transcript.](demo.gif)

```sh
hench start parser --model haiku --light --worktree --cwd ~/Code/app < brief.md
hench status parser
hench wait parser --for 30m
hench report parser
echo 'The empty-input test is missing. Add it.' | hench resume parser
```

`hench --help` lists the commands and `hench skill` prints the guide for agents.

## Not a harness

A harness, such as Claude Code or Pi, is the agent: it talks to the model, runs the tools and decides what's allowed. `hench` does none of that. It runs harnesses, and looks after them from the outside, as a process manager does with services.

| The agent                     | `hench`                                                   |
| ----------------------------- | --------------------------------------------------------- |
| Talks to the model            | Starts the agent in the background, and stops it          |
| Reads, edits and runs things  | Gives it a worktree and a time limit                      |
| Manages its context           | Keeps its transcript and report, in one format for all    |
| Checks permissions, or not    | Passes on its questions and your replies                  |

So you can change or mix agents and keep the same commands, list and transcripts. It also means that `hench` makes no agent smarter or safer, and that it doesn't plan or split up work: that's for you, or for the agent that starts the workers.

If one session only needs a hand with something short, its agent's own subagents are simpler. `hench` is for work that should outlive the session, run on another agent, or be watched and answered.

## Install

On macOS or Linux, with Homebrew:

```sh
brew install umayr/tap/hench
```

Or with Go 1.27 or newer: `go install github.com/umayr/hench@latest`.

This is a personal project, shared as it is. Issues and pull requests are welcome, but may wait.

## Agents

| Agent    | How it runs                  | Who checks its commands            | `--schema`                      |
| -------- | ---------------------------- | ---------------------------------- | ------------------------------- |
| `claude` | `claude -p`                  | Claude's auto permission mode      | Claude's own                    |
| `pi`     | `pi -p --mode json`          | **no one**                         | asked for, and the JSON checked |
| others   | over ACP, from your settings | the agent; what it asks is refused | asked for, and the JSON checked |

`--light` leaves out your hooks, plugins, skills and MCP servers (Claude and Pi). For Claude it keeps your permission rules, sandbox and environment settings, your own `CLAUDE.md` (but not files it imports) and `rules/`, and only the tools for files, commands and web search.

A Claude worker, full or light, reads the `AGENTS.md` and `CLAUDE.md` files of its folder itself, both of them, and only in folders Claude trusts. This needs Claude Code 2.1.285 or later.

`--worktree` gives the worker a git worktree and branch by its name. `hench rm` removes them, unless that would lose changes, commits or, without `--ignored`, files that git ignores.

A worker that can't go on without an answer ends its turn with a line that starts with `QUESTION:`. `hench wait` prints the question and exits with 3, and `hench resume` answers it. Each worker is told this with its first brief, except those with a `--schema`.

`--limit 1h` stops a turn that takes longer, so that a stuck worker doesn't go on using your quota. Such a turn has failed, and can be resumed. `hench resume` can also change the limit, `--budget`, `--model` and `--effort` for the turns from then on.

`--budget 15` fails a Claude turn once it has spent 15 dollars, and it can be resumed. `hench resume --budget 0` removes it. The amount is at API list prices, which a subscription doesn't pay, and Claude checks it between requests, so a turn can go a little over. Other agents have no such limit.

`hench heavy go test ./...` runs a command once fewer than two such commands run (`heavy` in the settings), counting every session and worker, and at low priority. Each worker is told, with its first brief, to put it in front of builds and tests: several that test at once can bring a machine to its knees. It doesn't go before a command with a queue of its own, such as one that runs on another machine.

`hench wait a b --any` returns when the first ends. When `wait` gives up on a worker that has been silent for a minute, it says for how long and in what, so wait in steps, such as `--for 10m`. A long test is silent too: look with `status` before you stop anything. `hench status` sums up what a worker is doing, or every running one when given no name, and the report's footer the tokens its turn used. `hench stop a b` stops both at the same time, or neither when a name is unknown.

## Look back

`hench` alone, in a terminal, lists the workers: those that need an answer, that run, and that ended. It says what each running one is doing, and for how long when that's a minute or more, and what each has used. Deleted workers come last and are dimmer. A worker's effort has a column of its own there, and is beside its model in `hench list`, a view and its title, such as `sonnet high`. The total at the bottom, when there's room, is of the turns that ended today, as far as their workers or transcripts are still there.

Type to filter the list, press Enter to read a transcript, and `q` or Esc to go back. `?` shows these keys:

| In the list | In a transcript | |
| ----------- | --------------- | - |
| Ctrl+F      | `/`             | Search, in all transcripts or in this one, with [fzf](https://github.com/junegunn/fzf). Enter goes to the line. |
| Ctrl+R      | `r`             | Reply, once the turn is over. Ctrl+E writes it in your `$EDITOR`. |
| Ctrl+Y      | `y`             | Copy the worker's last message. |
| Ctrl+D      | `d`             | Open its folder in [lazygit](https://github.com/jesseduffield/lazygit) or [tig](https://github.com/jonas/tig). |
| Ctrl+X      |                 | Stop it or, once it ended, delete it, after a `y`. As with `hench rm`, work that's nowhere else stays. |

fzf, lazygit and tig are optional: without them, those keys say what to install, and all else works. Any other program can take their place, under `[tools]` in the settings.

A transcript starts with the brief. Click it to read all of it.

`hench rm` deletes a worker's transcript with it. To keep those, set `history = "30d"`: the briefs, transcripts and reports of deleted workers then stay in the list for that long. They hold whatever the worker read or printed, secrets too. They are in `~/.local/state/hench/.history`; delete that folder to forget them all, also after you turn the setting off.

## Settings

`~/.config/hench/config.toml` (or under `$XDG_CONFIG_HOME`). `hench config` prints every setting with what it's for. Only this file is read, never one from a project, since a repository could otherwise choose what runs on your machine.

```toml
agent = "claude"
keep_logs = "14d" # Deletes workers that ended before that, except those with a worktree. Kept for good unless set.
history = "30d" # Keeps the transcripts of deleted workers for that long. None unless set.
worktrees = ".worktree" # Where --worktree puts them, from the top of the repository
heavy = 2 # How many `hench heavy` commands run at once; 0 for no limit
on_finish = 'say "$HENCH_NAME $HENCH_STATE"' # Not when hench's own process was killed

[pane]
open = "auto" # Rex, Herdr or tmux; "" for none
tmux = "tmux split-window -v -d {view}"
close_after = "1h" # Closes a view that long after its turn finished; "" for never

[agents.claude]
model = "haiku"
tools = ["Bash", "Read", "Edit"] # Its only built-in tools, instead of hench's choice

[agents.claude-acp] # Any ACP agent, by the command that starts it
acp = "claude-agent-acp"
app = "claude-code" # What Rex picks the icon by, when the name above isn't one it knows
model = "haiku"
options = { mode = "auto" } # The agent's own session options
allow = false # Grant what it asks permission for
background_limit = "1h" # End a turn that goes on only for something it left running

[view] # These are the defaults, from the Dracula theme
running = "#bd93f9"
ok = "#50fa7b"
failed = "#ff5555"
mixed = "#ffb86c" # Only some calls failed, or it needs an answer
background = "#21222c" # Of briefs and footers; the colours above tint it for their rows
text = "#f8f8f2" # On any of those backgrounds
spinner_ms = 80

[tools]
git = "tig status" # Any shell command, run in the worker's folder; "auto" is lazygit or else tig
search = "sk --delimiter '\t' --with-nth 2.. --exact" # Instead of fzf: it gets lines of an id, a tab and the text, and prints the one chosen
```

Colours are written as `#rrggbb`. The red, green and yellow in edits and commands are your terminal's own. These suit a light terminal:

```toml
[view]
running = "#7c3aed"
ok = "#15803d"
failed = "#dc2626"
mixed = "#b45309"
background = "#f0f0f4"
text = "#282a36"
```

A view gives its terminal a title, such as `parser · haiku low`, and says what the worker is doing, how its turn ended and the first line of its report. Rex shows these in its lists, with the icon of the agent, and marks a worker that needs an answer as blocked until it gets one. Other terminals ignore what they don't know.

After Rex restarts, it can bring the views back too, once you trust `hench` in its `init.lua`. A view you closed stays closed. A view stays open when its worker is deleted, but it can't come back after that.

A view closes by itself an hour after its turn finished, or after you last clicked, scrolled or typed in it. One whose turn failed, was stopped or waits for an answer stays until its worker is resumed or deleted. `close_after` changes the time. The pane goes with the view, unless your own pane command keeps it, such as with Rex's `--keep-open`. The worker stays: `hench attach` shows it again, and `hench rm` deletes it.

```lua
rex.set("resume.trust.hench", { command = { "hench", "attach", rex.match.name } })
```

## How it works

Each start or resume is a turn, run by a `hench _run` process of its own. Panes and commands only read the files it writes, so closing a pane doesn't touch the worker. There is no daemon.

They are in `~/.local/state/hench/NAME` (or under `$XDG_STATE_HOME`), numbered by turn:

- `log-N.jsonl`: what happened, as [ACP](https://agentclientprotocol.com) version 2 `session/update` notifications, whichever agent ran
- `raw-N.jsonl` and `errors-N.txt`: the agent's own output
- `brief-N.md` and `result-N.json`: what it was asked, and how it ended (`brief-N.md.sent` is the brief with what hench adds)

A turn is over when the agent exits. An ACP agent stays, so its turn is over once it has been idle for three seconds with nothing left in the background. An agent that has only ACP version 1 can't say what is in the background, so a command it leaves there is cut off; hench notes that in the log.

Claude says something each time the end of a background command wakes it. Its report is all it said at the end of a turn while nothing ran in the background, so that a late "noted" doesn't replace it, and then the last thing it said.

Waiting and watching start no programs: macOS checks each one that starts, and a few panes polling with `ps` once slowed a whole Mac.

## What it costs

Measured with four workers and four open views on a turn of 300 calls:

- A view uses about 0.5% of a core while the worker runs and none after, and 17 MB. The process that runs the worker uses almost none, and 8 to 16 MB.
- The list uses about 0.7% of a core while a worker runs, 0.2% otherwise (with 30 workers and 100 in the history), and 18 MB.
- The first request of a Claude worker, in the repository measured, is about 26,000 tokens, or 15,000 with `--light`. Tools a worker has no use for are left out, since each request describes all of them, and what differs between folders comes after the part that is cached, so workers share it.

## Tests

`go test ./...` runs hench itself against fake agents. `-short` skips the one that takes as long as an agent is given to stop.

To see whether an update of an agent broke something, run them for real. It takes two short turns of each, with the model given:

```sh
HENCH_REAL="claude=haiku pi=" go test -v -run RealAgents
```

## Licence

[MIT](LICENSE)
