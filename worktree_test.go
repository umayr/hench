package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/hench/internal/cli"
	"github.com/umayr/hench/internal/rig"
)

func TestRemovingSeveralWorkersLosesNoCommits(t *testing.T) {
	r := rig.New(t)
	repo := r.Repo("repo")
	r.OK("one", "start", "a", "--worktree", "--cwd", repo)
	a := filepath.Join(repo, ".worktree/a")
	r.Write("repo/.worktree/a/new", "b")
	r.Git(a, "add", ".")
	r.Git(a, "commit", "-q", "-m", "second")
	r.OK("one", "start", "b", "--worktree", "--cwd", a)
	r.OK("", "wait", "a", "b")
	rig.Matches(t, r.Run("", "rm", "a", "b").Err, "1 commit.*nothing was deleted")
	// Kept on b, it isn't lost with a.
	r.OK("", "rm", "a")
	rig.Matches(t, r.Run("", "rm", "b").Err, "1 commit")
	r.Git(repo, "merge", "-q", "b")
	r.OK("", "rm", "b")
}

func TestWorkerWithASlowWorktreeIsRunningFromTheStart(t *testing.T) {
	r := rig.New(t)
	repo := r.Repo("repo")
	r.Write("repo/.git/hooks/post-checkout", "#!/bin/sh\nsleep 6\n")
	r.OK("hold", "start", "parser", "--worktree", "--cwd", repo)
	rig.Equal(t, r.Run("", "wait", "parser", "--for", "0s").Code, cli.ExitRunning)
	rig.Matches(t, r.Run("", "rm", "parser").Err, "still running")
}

func TestWorktreeOfASubmoduleIsBesideItsFiles(t *testing.T) {
	r := rig.New(t)
	part, whole := r.Repo("part"), r.Repo("whole")
	r.Git(whole, "submodule", "--quiet", "add", part, "mod")
	r.OK("one", "start", "parser", "--worktree", "--cwd", filepath.Join(whole, "mod"))
	r.OK("", "wait", "parser")
	rig.Equal(t, r.Calls()[0].Cwd, filepath.Join(whole, "mod/.worktree/parser"))
	r.OK("", "rm", "parser")
}

func TestWorktreeWithSubmodulesIsOnlyRemovedWhenNothingIsLost(t *testing.T) {
	r := rig.New(t)
	part, whole := r.Repo("part"), r.Repo("whole")
	r.Write("part/.gitignore", "junk\n")
	r.Git(part, "add", ".")
	r.Git(part, "commit", "-q", "-m", "second")
	r.Git(whole, "submodule", "--quiet", "add", part, "mod")
	r.Git(whole, "commit", "-q", "-m", "second")
	r.OK("one", "start", "parser", "--worktree", "--cwd", whole)
	r.OK("", "wait", "parser")
	made := filepath.Join(whole, ".worktree/parser")
	mod := filepath.Join(made, "mod")
	r.Git(made, "submodule", "--quiet", "update", "--init")
	r.Git(whole, "config", "diff.ignoreSubmodules", "all")

	r.Write("whole/.worktree/parser/mod/junk", "x")
	rig.Matches(t, r.Run("", "rm", "parser").Err, "git ignores in .*mod/junk")
	r.Write("whole/.worktree/parser/mod/new", "x")
	rig.Matches(t, r.Run("", "rm", "parser", "--ignored").Err, "uncommitted changes in .*/mod;")
	r.Git(mod, "checkout", "-q", "-b", "mine")
	r.Git(mod, "add", ".")
	r.Git(mod, "commit", "-q", "-m", "third")
	r.Git(mod, "checkout", "-q", "--detach", "HEAD~1")
	rig.Matches(t, r.Run("", "rm", "parser", "--ignored").Err, `1 commit\(s\) in .*/mod that aren't pushed`)
	r.Git(mod, "push", "-q", "origin", "mine")
	r.OK("", "rm", "parser", "--ignored")
	_, err := os.Stat(made)
	rig.Equal(t, os.IsNotExist(err), true)
	rig.Equal(t, r.Git(whole, "branch", "--list", "parser"), "")
}

func TestWorkerCanBeRemovedAfterItsRepository(t *testing.T) {
	r := rig.New(t)
	repo := r.Repo("repo")
	r.OK("one", "start", "parser", "--worktree", "--cwd", repo)
	r.OK("", "wait", "parser")
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	r.OK("", "rm", "parser")
}

func TestWorktreeIsMadeAndOnlyRemovedWhenNothingIsLost(t *testing.T) {
	r := rig.New(t)
	repo := filepath.Join(r.Root, "repo")
	run := r.Git
	r.Write("repo/sub/file", "a")
	run(repo, "init", "-q", "-b", "main")
	run(repo, "add", ".")
	run(repo, "commit", "-q", "-m", "first")
	made := filepath.Join(repo, ".worktree/parser")

	r.OK("one", "start", "parser", "--worktree", "--cwd", filepath.Join(repo, "sub"))
	r.OK("", "wait", "parser")
	rig.Equal(t, r.Calls()[0].Cwd, filepath.Join(made, "sub"))
	rig.Equal(t, run(made, "branch", "--show-current"), "parser")
	// The branch is taken, and the refused worker leaves nothing behind.
	run(repo, "branch", "taken")
	rig.Matches(t, r.Run("one", "start", "taken", "--worktree", "--cwd", repo).Err, "already exists")
	rig.Matches(t, r.Run("", "report", "taken").Err, "no worker")

	r.Write("repo/.git/info/exclude", ".worktree\nresults\n")
	r.Write("repo/.worktree/parser/results/data", "c")
	rig.Matches(t, r.Run("", "rm", "parser").Err, `files that git ignores in \S+: results/; nothing was deleted.*--ignored`)
	r.Write("repo/.worktree/parser/new", "b")
	run(repo, "config", "status.showUntrackedFiles", "no")
	rig.Matches(t, r.Run("", "rm", "parser", "--ignored").Err, "uncommitted changes")
	rig.Matches(t, r.Run("", "rm", "parser").Err, "uncommitted changes in .*nothing was deleted")
	run(made, "add", ".")
	run(made, "commit", "-q", "-m", "second")
	rig.Matches(t, r.Run("", "rm", "parser").Err, `1 commit\(s\) on parser that no branch you keep has`)
	run(made, "checkout", "-q", "--detach")
	run(made, "branch", "-q", "-D", "parser")
	rig.Matches(t, r.Run("", "rm", "parser").Err, "1 commit")
	run(repo, "merge", "-q", run(made, "rev-parse", "HEAD"))
	rig.Matches(t, r.Run("", "rm", "parser").Err, "git ignores")
	r.OK("", "rm", "parser", "--ignored")
	rig.Equal(t, strings.Contains(run(repo, "worktree", "list"), "parser"), false)

	r.OK("one", "start", "parser", "--worktree", "--cwd", repo)
	r.OK("", "wait", "parser")
	r.OK("", "rm", "parser", "--keep-worktree")
	rig.Equal(t, run(made, "branch", "--show-current"), "parser")
	rig.Matches(t, r.Run("one", "start", "nogit", "--worktree").Err, "not a git repository")
}
