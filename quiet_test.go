package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/rig"
)

func TestWaitSaysThatARunningWorkerIsQuiet(t *testing.T) {
	r := rig.New(t)
	// start gives a worker that has logged all it's going to.
	start := func(name, brief, last string) {
		r.OK(brief, "start", name, "--no-pane")
		rig.Until(t, name, func() bool {
			return strings.Contains(r.Read("state/hench/"+name+"/log-1.jsonl"), last)
		})
	}
	// age makes all of a log as old as that. It keeps its length, since the worker
	// still has it open.
	age := func(name string, by time.Duration) {
		file := "state/hench/" + name + "/log-1.jsonl"
		at := fmt.Sprintf(`"hench/at":%d`, time.Now().Add(-by).UnixMilli())
		r.Write(file, regexp.MustCompile(`"hench/at":\d+`).ReplaceAllString(r.Read(file), at))
	}
	waited := func(args ...string) string {
		got := r.Run("", append([]string{"wait"}, append(args, "--for", "0s")...)...)
		rig.Equal(t, got.Code, cli.ExitRunning)
		return got.Out
	}

	start("parser", "busy", "go test")
	rig.Equal(t, waited("parser"), "parser: still running\n")
	age("parser", 30*time.Second)
	rig.Equal(t, waited("parser"), "parser: still running\n")
	age("parser", 9*time.Minute+20*time.Second)
	rig.Matches(t, waited("parser"), `^parser: still running, quiet for 9m \d+s, in Bash: \$ go test \./\.\.\.\n$`)
	json := waited("parser", "--json")
	rig.Matches(t, json, `"state":"running","reason":"still running"`)
	rig.Equal(t, strings.Contains(json, "quiet"), false)

	// One that has no call to name, beside one that isn't quiet.
	start("other", "hold", "running")
	rig.Matches(t, waited("other", "parser"), `^other: still running\nparser: still running, quiet for .*\n$`)
	age("other", time.Hour)
	rig.Matches(t, waited("other"), `^other: still running, quiet for 1h 0m, thinking\n$`)
}
