package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/hench/internal/agent"
	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/rig"
	"github.com/umayr/hench/internal/tui"
	"github.com/umayr/hench/internal/worker"
)

// TestRealAgents runs the agents themselves, which the other tests only imitate, to
// find what an update of theirs broke. It uses their models, so it only runs when told
// which: HENCH_REAL="claude=haiku pi=small" go test -v -run RealAgents
func TestRealAgents(t *testing.T) {
	chosen := strings.Fields(os.Getenv("HENCH_REAL"))
	if len(chosen) == 0 {
		t.Skip("HENCH_REAL names no agents")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HENCH_TEST_AS", "hench")
	folder := t.TempDir()
	self, _ := os.Executable()
	run := func(t *testing.T, input string, want int, args ...string) string {
		t.Helper()
		cmd := exec.Command(self, args...)
		cmd.Stdin = strings.NewReader(input)
		out, _ := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code != want {
			t.Fatalf("%v: exit %d, not %d\n%s", args, code, want, out)
		}
		return string(out)
	}
	for _, each := range chosen {
		agent, model, _ := strings.Cut(each, "=")
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			start := []string{"start", agent, "--agent", agent, "--no-pane", "--limit", "3m", "--cwd", folder}
			if model != "" {
				start = append(start, "--model", model)
			}
			if agent == "claude" || agent == "pi" {
				start = append(start, "--light")
			}
			run(t, "Run `echo $((6*7))` in a shell. Then you need my cat's name to finish, which no file says, so ask me for it.", 0, start...)
			t.Cleanup(func() { run(t, "", 0, "stop", agent) })
			run(t, "", cli.ExitAsking, "wait", agent, "--for", "4m")
			var p tui.Progress
			if err := json.Unmarshal([]byte(run(t, "", 0, "status", agent, "--json")), &p); err != nil {
				t.Fatal(err)
			}
			t.Log(p)
			rig.Equal(t, p.Calls > 0 && p.Failed == 0, true)
			rig.Equal(t, p.Usage != nil && p.Usage.Output > 0, true)
			run(t, "Mittens. Now reply with only the command's output and the name.", 0, "resume", agent, "--no-pane")
			run(t, "", 0, "wait", agent, "--for", "4m")
			rig.Matches(t, run(t, "", 0, "report", agent), `(?s)42.*Mittens`)
			if agent == "claude" {
				checkClaudeTools(t, agent)
			}
		})
	}
}

// checkClaudeTools finds a tool that Claude renamed or dropped: it ignores names it
// doesn't know.
func checkClaudeTools(t *testing.T, name string) {
	w, err := worker.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(w.Files(1).Raw)
	for line := range strings.Lines(string(data)) {
		var event struct {
			Subtype string
			Tools   []string
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Subtype == "init" {
			for _, tool := range strings.Split(agent.ClaudeTools, ",") {
				if !slices.Contains(event.Tools, tool) {
					t.Errorf("Claude has no tool %s; it has %v", tool, event.Tools)
				}
			}
			return
		}
	}
	t.Error("Claude didn't say which tools it has")
}
