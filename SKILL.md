---
name: hench
description: Run headless coding agents (Claude, Pi or any ACP agent) in the background with the hench CLI, wait for them, read their reports and send them follow-ups. Use for scoped work that needs its own checkout or takes more than a few minutes.
---

# hench

`hench` runs a worker: a coding agent with no one at the keyboard. You write the brief, it works in the background, and you read its report. The user can watch it in a pane.

It only runs agents; it isn't one. It doesn't plan, split up work or check what a worker did: that's yours. What a worker may do is up to its own agent.

Use it for work that needs its own checkout, takes more than a few minutes, should outlive your session or suits another agent. For a short search or question, your own subagents are quicker, if you have them.

```sh
hench start parser --worktree --cwd ~/Code/app < brief.md
hench wait parser --for 30m     # 0 finished, 1 failed, 3 needs an answer, 124 still running
hench report parser             # what it reported at the end
hench resume parser <<< 'The empty-input test is missing. Add it.'
hench rm parser                 # once its work is merged and you no longer need its logs
```

## Write the brief

A worker knows only its brief and the folder's own instructions. Say:

- the goal, and the files or folders it may change
- the rules that apply, and what it must not do
- the check that shows it's done, and to report what it ran and the outcome

It starts in `--cwd`, or the current folder. Give each worker that edits files a checkout of its own: `--worktree` makes one, in `.worktree/NAME` on a new branch NAME, from the commit `--cwd` is on. Uncommitted changes aren't in it. `start` prints its path as `cwd`. `rm` removes the folder and branch too, but refuses while they hold changes or commits that are nowhere else. Commit or merge those first, or use `--keep-worktree`. It also refuses while there are files that git ignores, and names them: copy any results you need, then use `--ignored`.

## Choose the agent

- `--agent claude` runs Claude Code in its auto permission mode, which checks each command. `--model` is `sonnet` unless given.
- `--agent pi` runs Pi. **Nothing checks its commands**, so give it only work you'd let run unattended.
- Others are in the user's settings (`hench config`). They speak ACP. What they ask permission for is refused unless the settings allow it.

Choose the effort for each job and pass `--effort`: `low` for simple, mechanical work, `medium` for most, `high` for hard or long jobs, `xhigh` only when `high` fell short. Pi's comes from its profile.

`--light` leaves out all skills, and the user's hooks, plugins and MCP servers. It makes the prompt about 40% shorter, and that is sent again with every step, so use it whenever the work needs none of them. The user's own `CLAUDE.md` and the repository's `AGENTS.md` files still apply. ACP agents don't have it.

`--schema FILE` makes the report JSON that matches a JSON Schema. A turn whose answer doesn't match has failed.

## While it runs

- Wait with `hench wait NAME... --for DURATION`, never with `sleep` or a loop. With `--any` it returns as soon as one of them has ended. Run it in the background if you can be told when it ends. It says when a running worker has gone quiet, so wait in steps, such as `--for 10m`, and look with `status` before stopping anything, since a long test is silent too.
- `hench status NAME...` says in a few lines what a worker is doing: how many calls, the current one and for how long, its last message. Without a name it covers all that are running. Use it, not the log, to see whether one is stuck.
- `hench list` shows every worker and its state. `--json` works on `wait`, `status`, `report` and `list`.
- Start one you won't watch with `--limit 1h`, or as long as the work may need. A turn that takes longer is stopped and has failed; `resume` goes on with it.
- For Claude, `--budget USD` does the same for what a turn spends, at API list prices. `resume --budget 0` removes it.
- `hench heavy CMD…` runs a build, test suite or browser run once few enough of them run, in all sessions together. Workers are told to use it, so the brief needn't say so; use it for your own too. The wait counts towards your command's timeout. Leave it off what has a queue of its own, such as work sent to another machine.
- `hench stop NAME...` stops workers, all at once. `hench resume` picks a session up again.
- A worker is one session: `resume` works only once its turn has ended, and keeps what it learned. `resume NAME --model MODEL` goes on with another model, such as a stronger one when it struggles. If a turn ended before the agent did anything, its brief is sent again with your message.

## When it asks

A worker that can't go on without something only you know ends its turn with a question. `wait` then exits with 3 and prints it, and `report` has the rest. Answer with `hench resume NAME`, or ask the user when it's theirs to decide. Workers with a `--schema` can't ask. A brief that says enough is quicker than an answer.

## When it ends

Check the work itself, such as the diff and the tests, not only the report. `report` also names tool calls that were denied. When a turn failed, it prints the path of the log. Next to `log-N.jsonl` are `errors-N.txt`, what the agent wrote on standard error, and `raw-N.jsonl`, its own output.

Remove a worker with `hench rm` as soon as you've accepted its work and won't resume it, within an hour of its end at most. Keep one whose question, failure or unmerged work is still open. Views close by themselves an hour after a turn finished, but workers stay until you remove them.

Leave other people's workers alone: stop or remove only those you started.
