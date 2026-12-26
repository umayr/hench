package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/hench/internal/agent"
	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/rig"
)

const noMatch = "no answer matching the schema"

func TestPiWorker(t *testing.T) {
	r := rig.New(t)
	r.Write("profiles.json", `{"defaultProfile":"economy","profiles":{"economy":{"model":"claude-bridge/small","effort":"low"},"standard":{"model":"claude-bridge/medium","effort":"high"}}}`)
	r.Config("[agents.pi]\nprofiles = '~/profiles.json'\n")
	r.OK("one", "start", "parser", "--agent", "pi", "--model", "standard")
	r.OK("", "wait", "parser")
	shown := r.OK("", "attach", "parser")
	// These come through different pipes, in either order.
	rig.Matches(t, shown, "a real problem")
	rig.Matches(t, shown, `(?s)did one.*✓ finished in \d+s`)
	rig.Equal(t, strings.Contains(shown, "No project session"), false)
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser")
	rig.Equal(t, r.OK("", "report", "parser"), "did two\n")
	calls := r.Calls()
	for _, call := range calls {
		rig.Equal(t, call.After("--session-id"), calls[0].After("--session-id"))
		rig.Equal(t, call.After("--model")+" "+call.After("--thinking"), "claude-bridge/medium high")
		rig.Equal(t, call.Has("PI_SUBAGENT_CHILD"), true)
	}
	// Pi exits with 0 when the model fails.
	r.OK("fail", "resume", "parser")
	rig.Equal(t, r.Run("", "wait", "parser").Out, "parser: no such model\n")
	r.OK("again", "resume", "parser")
	rig.Matches(t, r.OK("", "wait", "parser"), "finished")
	r.OK("hold", "resume", "parser")
	rig.Until(t, "the agent", func() bool { return len(r.Calls()) == 5 })
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: stopped\n")

	rig.Matches(t, r.Run("one", "start", "x", "--agent", "pi", "--model", "anthropic/y").Err, `not a worker profile; there are: economy, standard`)
	rig.Matches(t, r.Run("one", "start", "x", "--agent", "pi", "--effort", "high").Err, "comes from its profile")
	rig.Matches(t, r.Run("one", "start", "x", "--agent", "nope").Err, `nope is not one of: claude, free, new, old, pi`)
	// Without its provider, a light Pi would quietly use another model.
	r.OK("one", "start", "light", "--agent", "pi", "--light")
	rig.Matches(t, r.Run("", "wait", "light").Out, "needs the pi-claude-bridge Pi package")
	r.Write(".pi/agent/npm/node_modules/pi-claude-bridge/package.json", `{"pi":{"extensions":["src/index.ts"]}}`)
	r.OK("one", "resume", "light")
	r.OK("", "wait", "light")
	rig.Matches(t, r.Calls()[5].After("-e"), `pi-claude-bridge/src/index.ts$`)
}

func TestACPWorker(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser", "--agent", "new")
	r.OK("", "wait", "parser")
	rig.Equal(t, r.OK("", "report", "parser"), "did one\n")
	sent := r.Read("calls")
	for _, want := range []string{
		`"configId":"llm","sessionId":"given","type":"id","value":"big"`,
		`"configId":"mode","sessionId":"given","type":"id","value":"auto"`,
		`"configId":"fast","sessionId":"given","type":"boolean","value":true`,
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("%s not in %s", want, sent)
		}
	}
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser")
	rig.Matches(t, r.Read("calls"), `"method":"session/resume","params":\{[^}]*"sessionId":"given"`)
	rig.Matches(t, r.OK("", "attach", "parser"), "did two")
	rig.Equal(t, strings.Contains(r.OK("", "attach", "parser"), "history"), false)
}

func TestACPWorkerWaitsForWorkInTheBackground(t *testing.T) {
	r := rig.New(t)
	r.OK("background", "start", "parser", "--agent", "new")
	rig.Equal(t, r.OK("", "wait", "parser", "--for", "30s"), "parser: finished\n")
	rig.Equal(t, r.OK("", "report", "parser"), "WOKEN\n")
}

func TestACPTurnEndsThoughSomethingWasForgottenInTheBackground(t *testing.T) {
	r := rig.New(t)
	r.Config("[agents.short]\nacp = 'acp v2'\nbackground_limit = '1s'\n")
	r.OK("forget", "start", "parser", "--agent", "short")
	rig.Equal(t, r.OK("", "wait", "parser", "--for", "20s"), "parser: finished\n")
	rig.Matches(t, r.OK("", "attach", "parser"), `(?s)SERVING.*left something running in the background for 1s`)
	r.Config("[agents.short]\nacp = 'acp v2'\nbackground_limit = 'x'\n")
	rig.Matches(t, r.Run("one", "start", "other").Err, "agents.short: background_limit")
}

func TestACPTakesEffortButNotLight(t *testing.T) {
	r := rig.New(t)
	rig.Matches(t, r.Run("one", "start", "parser", "--agent", "new", "--light").Err, "new has no --light")
	r.OK("one", "start", "parser", "--agent", "new", "--effort", "high")
	r.OK("", "wait", "parser")
	rig.Matches(t, r.Read("calls"), `"configId":"depth","sessionId":"given","type":"id","value":"high"`)
}

func TestACPPermissionIsRefusedUnlessAllowed(t *testing.T) {
	r := rig.New(t)
	for agent, want := range map[string]string{"new": `"optionId":"no".*"denied":\["Run rm"\]`, "free": `"optionId":"yes".*"denied":\[\]`} {
		r.OK("ask", "start", agent, "--agent", agent)
		rig.Matches(t, strings.ReplaceAll(r.OK("", "wait", agent, "--json"), `\"`, `"`), want)
	}
}

func TestACPWorkerStopsAndFailsLikeOthers(t *testing.T) {
	r := rig.New(t)
	r.OK("hold", "start", "parser", "--agent", "new")
	rig.Until(t, "the prompt", func() bool { return strings.Contains(r.Read("calls"), "session/prompt") })
	rig.Equal(t, r.OK("", "stop", "parser"), "parser: stopped\n")
	r.OK("die", "start", "other", "--agent", "new")
	rig.Equal(t, r.Run("", "wait", "other").Out, "other: no result, exit 3\n")
}

func TestACPVersion1(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "parser", "--agent", "old")
	r.OK("", "wait", "parser")
	rig.Equal(t, r.OK("", "report", "parser"), "did one\n")
	rig.Matches(t, r.OK("", "attach", "parser"), `(?s)✓ Run.*ls.*did one.*speaks ACP version 1`)
	rig.Matches(t, r.Read("state/hench/parser/log-1.jsonl"), `"messageId":"message-1"`)
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser")
	rig.Matches(t, r.Read("calls"), `"method":"session/load"`)
	rig.Equal(t, r.OK("", "report", "parser"), "did two\n")
}

func TestWorkerGetsOnlyUsefulTools(t *testing.T) {
	r := rig.New(t)
	r.OK("one", "start", "full")
	r.OK("", "wait", "full")
	r.OK("one", "start", "light", "--light")
	r.OK("", "wait", "light")
	r.Config("[agents.claude]\ntools = ['default']\n")
	r.OK("one", "start", "all", "--light")
	r.OK("", "wait", "all")
	calls := r.Calls()
	rig.Matches(t, calls[0].After("--disallowedTools"), `^Task,.*Workflow$`)
	rig.Equal(t, calls[1].After("--tools"), agent.ClaudeTools)
	rig.Equal(t, calls[2].After("--tools"), "default")
}

func TestLightWorkerKeepsTheRules(t *testing.T) {
	r := rig.New(t)
	r.Write("settings.json", `{"autoMode":{"deny":["x"]},"permissions":{"deny":["y"]},"sandbox":{"enabled":true},"env":{"TOKEN":"secret"},"hooks":{"z":[]}}`)
	r.Write("rules/style.md", "my style")
	r.Write("CLAUDE.md", "my own rules") // The rig's home is also its Claude folder.
	r.Write("AGENTS.md", "rules")
	r.OK("one", "start", "parser", "--light")
	r.OK("", "wait", "parser")
	r.OK("two", "resume", "parser")
	r.OK("", "wait", "parser")
	r.OK("one", "start", "full")
	r.OK("", "wait", "full")
	calls := r.Calls()
	agents := `"pluginConfigs":{"cc-plugin-agents-md@builtin":{"options":{"instructionFiles":"claude-md-and-agents-md"}}}}`
	excludes := `"claudeMdExcludes":["` + r.Root + `/CLAUDE.md","` + r.Root + `/rules/**"],`
	for _, call := range calls[:2] {
		rig.Equal(t, call.After("--settings"), `{"autoMode":{"deny":["x"]},"permissions":{"deny":["y"]},"sandbox":{"enabled":true},`+excludes+agents)
		rig.Equal(t, slices.Contains(call.Env, "TOKEN=secret"), true)
		rig.Equal(t, strings.Contains(strings.Join(call.Args, " "), "secret"), false)
		rules := r.Read(strings.TrimPrefix(call.After("--append-system-prompt-file"), r.Root))
		// The user's own only: Claude reads every AGENTS.md itself.
		rig.Equal(t, rules, "Instructions from "+r.Root+"/CLAUDE.md:\n\nmy own rules\n\nInstructions from "+r.Root+"/rules/style.md:\n\nmy style\n\n")
		rig.Equal(t, slices.Contains(call.Args, "--strict-mcp-config"), true)
	}
	// A full worker reads all of them, and only has to be told to.
	rig.Equal(t, calls[2].After("--settings"), "{"+agents)
	rig.Equal(t, slices.Contains(calls[2].Args, "--setting-sources"), false)
	rig.Equal(t, slices.Contains(calls[2].Args, "--append-system-prompt-file"), false)
	for _, call := range calls {
		settings := 0
		for _, arg := range call.Args {
			if arg == "--settings" {
				settings++
			}
		}
		rig.Equal(t, settings, 1)
	}
	r.Config("[agents.claude]\nlight = true\n")
	for name, flags := range map[string][]string{"set": nil, "unset": {"--no-light"}} {
		r.OK("one", append([]string{"start", name}, flags...)...)
		r.OK("", "wait", name)
		calls := r.Calls()
		rig.Equal(t, slices.Contains(calls[len(calls)-1].Args, "--setting-sources"), name == "set")
	}
}

func TestSchemaMakesTheReportJSON(t *testing.T) {
	r := rig.New(t)
	schema := r.Write("schema.json", `{ "type": "object", "required": ["n"] }`)
	r.OK("one", "start", "parser", "--schema", schema)
	r.OK("", "wait", "parser")
	rig.Equal(t, r.OK("", "report", "parser"), "{\n  \"n\": 1\n}\n")
	rig.Matches(t, r.OK("", "report", "parser", "--json"), `"state":"finished".*"data":\{"n":1\}`)
	r.OK("prose", "resume", "parser")
	rig.Matches(t, r.Run("", "wait", "parser").Out, noMatch)
	for _, call := range r.Calls() {
		rig.Matches(t, call.After("--json-schema"), `^\{\s*"type": "object"`)
	}
	// Pi has no option for it, so it's asked, and its answer checked.
	for answer, data := range map[string]string{
		`{"n":2}`: `"data":{"n":2}`, "Here:\n```json\n{\"n\":3}\n```": `"data":{"n":3}`, `{"m":1}`: noMatch, "none": noMatch,
	} {
		name := fmt.Sprintf("pi-%x", answer)
		r.OK(answer, "start", name, "--agent", "pi", "--schema", schema)
		if got := r.Run("", "wait", name, "--json").Out; !strings.Contains(got, data) {
			t.Fatalf("%s: %s", answer, got)
		}
	}
	r.Write("schema.json", `{"type": 5}`)
	rig.Equal(t, r.Run("one", "start", "other", "--schema", schema).Code, 1)
	rig.Matches(t, r.Run("", "report", "other").Err, "no worker named")
}

func TestErrorResultIsAFailureThoughClaudeExitsWith0(t *testing.T) {
	r := rig.New(t)
	r.OK("fail", "start", "parser")
	rig.Equal(t, r.Run("", "wait", "parser").Code, 1)
	got := r.Run("", "report", "parser")
	rig.Equal(t, got.Code, 1)
	rig.Matches(t, got.Err, `parser failed \(broke\); log: \S+/log-1.jsonl`)
}

func TestClaudeCanBeGivenABudget(t *testing.T) {
	r := rig.New(t)
	r.OK("overspend", "start", "parser", "--budget", "15.00")
	rig.Equal(t, r.Run("", "wait", "parser").Out, "parser: reached its budget of $15\n")
	// It stays for later turns, until it's changed, and the session goes on.
	for _, flags := range [][]string{nil, {"--budget", "0.5"}, {"--budget", "0"}, nil} {
		r.OK("two", append([]string{"resume", "parser"}, flags...)...)
		r.OK("", "wait", "parser")
	}
	var budgets []string
	for _, call := range r.Calls() {
		budgets = append(budgets, call.After("--max-budget-usd"))
	}
	rig.Same(t, budgets, "15", "15", "0.5", "", "")
	rig.Equal(t, r.Calls()[1].After("--resume"), r.Calls()[0].After("--session-id"))

	refused := func(want string, args ...string) {
		t.Helper()
		got := r.Run("one", args...)
		rig.Equal(t, got.Code, cli.ExitUsage)
		rig.Matches(t, got.Err, want)
	}
	for _, amount := range []string{"0", "-1", "lots", "NaN", "Inf", "$5"} {
		refused("budget", "start", "other", "--budget="+amount)
	}
	refused("budget", "resume", "parser", "--budget=-1")
	for _, name := range []string{"pi", "new"} {
		refused(name+" has no --budget", "start", "other", "--agent", name, "--budget", "5")
		r.OK("one", "start", name, "--agent", name)
		r.OK("", "wait", name)
		refused(name+" has no --budget", "resume", name, "--budget", "0")
	}
}
