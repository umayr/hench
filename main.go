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
	_ "embed"
	"os"
	"runtime/debug"
	"strings"

	"github.com/umayr/hench/internal/cli"
)

// version is set by who builds a release.
var version string

//go:embed SKILL.md
var skill string

func main() {
	os.Exit(cli.Run(os.Args[1:], cli.Build{Version: versionOf(version), Skill: skill}, os.Stdout, os.Stderr))
}

// versionOf is the version that was set, or the one Go knows when go install fetched it.
func versionOf(set string) string {
	if set != "" {
		return set
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}
