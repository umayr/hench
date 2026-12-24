# Working on hench

This is for agents that change `hench` itself. To run workers with it, read `SKILL.md`.

## What belongs in it

`hench` runs coding agents and isn't one. It starts an agent, follows its output, and keeps its transcript and report.

- Leave to the agents: talking to models, running tools, managing context and deciding on permissions.
- Leave to whoever starts the workers: planning, splitting up work and judging the results.
- What differs between agents stays in `internal/agent`. The rest reads one format, the ACP updates in `log-N.jsonl`.
- There is no daemon. Each turn is a `hench _run` process that writes files, and every command and view only reads them.
- Settings come from the user's own file, never from a project: a repository could otherwise choose what runs on the machine.

## Where things are

`main.go` stays at the top, so that `go install github.com/umayr/hench@latest` works. Under `internal`, each package may use those below it, never one above:

| Package | What it has |
| --- | --- |
| `cli` | The commands, their flags and exit codes |
| `tui` | The list, the view of a transcript, and progress in words |
| `agent` | Running a turn with Claude, Pi or an ACP agent |
| `transcript` | Logs, read as messages and calls |
| `worker` | Workers on disk: turns, states, history, worktrees |
| `config` | The user's settings |
| `acp`, `proc`, `disk` | ACP's messages, processes, small files |

A test is beside what it tests. Those at the top run hench from end to end, with the fake agents in `internal/rig`.

## Rules

- Workers can print anything. Text from them goes through `clean` before a terminal gets it, and through `quote` before a shell does.
- What waits or watches starts no programs, since each start is slow on macOS. Measure anything that keeps running, idle and busy, with several at once, before it's merged.
- fzf, lazygit, tig and the terminals are optional. Without them, say what to install and let all else work.
- Never delete a worker's changes or commits that are nowhere else.

## Checks

```sh
make check   # Formatting, go vet, staticcheck and the tests. `make` lists the rest.
```

CI runs the same on every pull request. Run it on a Mac before tagging, since a release doesn't wait for the tests on macOS. A pushed tag such as `v1.2.3` becomes a GitHub release, with programs to download; the Homebrew formula is updated by hand.

The tests run hench itself against fake agents, in a home of their own, and cost no tokens. `TestRealAgents` runs real ones, and only when `HENCH_REAL` is set: ask first.

## Docs

`README.md` is for people. `SKILL.md` is for agents that run workers; it's built into the program and printed by `hench skill`, so a change to it reaches users with the next release. An agent that read it sends it along with every request, so keep it short. Update both when a command, key or setting changes.
