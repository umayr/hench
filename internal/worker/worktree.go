package worker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/disk"
)

var errIgnored = errors.New("ignored files")

func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) && len(failed.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(failed.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// addWorktree gives the worker a folder and a branch of its own, both by its name,
// from the commit its folder is on. It works in the same place inside the new one.
func (w *Worker) addWorktree(folder string) error {
	found, err := git(w.Cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	inside, err := git(w.Cwd, "rev-parse", "--show-prefix")
	if err != nil {
		return err
	}
	// The main checkout, even from another worktree. A submodule's data is elsewhere.
	repo, usual := strings.CutSuffix(found, "/.git")
	if !usual {
		if repo, err = git(w.Cwd, "rev-parse", "--show-toplevel"); err != nil {
			return err
		}
	}
	path := disk.ExpandHome(folder)
	if !filepath.IsAbs(path) {
		path = filepath.Join(repo, path)
	}
	path = filepath.Join(path, w.Name)
	if _, err := git(w.Cwd, "worktree", "add", "-q", "-b", w.Name, path); err != nil {
		return err
	}
	w.Repo, w.Worktree, w.Branch, w.Cwd = repo, path, w.Name, filepath.Join(path, inside)
	return nil
}

// WorktreeGone says whether nothing is left of the worktree: it was never made, or it
// was deleted with its repository.
func (w *Worker) WorktreeGone() bool {
	_, folder := os.Stat(w.Worktree)
	_, repo := os.Stat(w.Repo)
	return w.Worktree == "" || errors.Is(folder, fs.ErrNotExist) && errors.Is(repo, fs.ErrNotExist)
}

// submodules are the ones checked out in a worktree, and theirs. Each has a clone of its
// own there.
func submodules(dir string) ([]string, error) {
	if !disk.IsFile(filepath.Join(dir, ".gitmodules")) {
		return nil, nil
	}
	found, err := git(dir, "submodule", "--quiet", "foreach", "--quiet", "--recursive", "pwd")
	if err != nil || found == "" {
		return nil, err
	}
	return strings.Split(found, "\n"), nil
}

// unsaved says what would be lost with the worker's folder and branch, if anything.
// Branches that are to be deleted with it save nothing.
func (w *Worker) unsaved(ignoredToo bool, deleted []*Worker) (string, error) {
	if w.WorktreeGone() {
		return "", nil
	}
	var refs, ignored []string
	if _, err := os.Stat(w.Worktree); err == nil {
		modules, err := submodules(w.Worktree)
		if err != nil {
			return "", err
		}
		for _, dir := range append(modules, w.Worktree) {
			// Said outright, since the user's git settings can hide these.
			status, err := git(dir, "status", "--porcelain", "--untracked-files=normal", "--ignored", "--ignore-submodules=none")
			if err != nil {
				return "", err
			}
			for line := range strings.Lines(status) {
				name, isIgnored := strings.CutPrefix(strings.TrimSpace(line), "!! ")
				if !isIgnored {
					return "uncommitted changes in " + dir, nil
				}
				if dir != w.Worktree {
					name = filepath.Join(filepath.Base(dir), name)
				}
				ignored = append(ignored, name)
			}
		}
		// A submodule's branches and stashes go with the folder.
		for _, dir := range modules {
			count, err := git(dir, "rev-list", "--count", "--all", "HEAD", "--not", "--remotes")
			if err != nil {
				return "", err
			}
			if count != "0" {
				return fmt.Sprintf("%s commit(s) in %s that aren't pushed", count, dir), nil
			}
		}
		// The worker may have left its branch for another commit.
		head, err := git(w.Worktree, "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		refs = append(refs, head)
	}
	if w.hasBranch() {
		refs = append(refs, "refs/heads/"+w.Branch)
	}
	if len(refs) == 0 {
		return "", nil
	}
	args := append([]string{"rev-list", "--count"}, refs...)
	args = append(args, "--not")
	for _, other := range deleted {
		if other.Repo == w.Repo {
			args = append(args, "--exclude="+other.Branch)
		}
	}
	count, err := git(w.Repo, append(args, "--branches", "--remotes")...)
	if err != nil {
		return "", err
	}
	if count != "0" {
		return fmt.Sprintf("%s commit(s) on %s that no branch you keep has", count, w.Branch), nil
	}
	if len(ignored) > 0 && !ignoredToo {
		more := ""
		if len(ignored) > 5 {
			more = fmt.Sprintf(" and %d more", len(ignored)-5)
			ignored = ignored[:5]
		}
		return fmt.Sprintf("files that git ignores in %s: %s%s", w.Worktree, strings.Join(ignored, ", "), more), errIgnored
	}
	return "", nil
}

func (w *Worker) hasBranch() bool {
	_, err := git(w.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+w.Branch)
	return err == nil
}

// removeWorktree deletes the folder and the branch. Ask unsaved first.
func (w *Worker) removeWorktree() error {
	if w.WorktreeGone() {
		return nil
	}
	if _, err := os.Stat(w.Worktree); err == nil {
		modules, err := submodules(w.Worktree)
		if err != nil {
			return err
		}
		args := []string{"worktree", "remove", w.Worktree}
		if len(modules) > 0 {
			// git doesn't remove these otherwise. Without it, git checks for changes once more.
			args = append(args, "--force")
		}
		if _, err := git(w.Repo, args...); err != nil {
			return err
		}
	} else if _, err := git(w.Repo, "worktree", "prune"); err != nil {
		return err
	}
	if !w.hasBranch() {
		return nil
	}
	_, err := git(w.Repo, "branch", "-q", "-D", w.Branch)
	return err
}

// CheckUnsaved fails when deleting the workers would lose any work.
func CheckUnsaved(all []*Worker, ignoredToo bool) error {
	for _, w := range all {
		left, err := w.unsaved(ignoredToo, all)
		switch {
		case errors.Is(err, errIgnored):
			return fmt.Errorf("%s has %s; nothing was deleted. Copy what's needed, then use --ignored to delete them", w.Name, left)
		case err != nil:
			return err
		case left != "":
			return fmt.Errorf("%s has %s; nothing was deleted. Merge or push it, or use --keep-worktree", w.Name, left)
		}
	}
	return nil
}

// Delete removes the worker and, unless it's to be kept, its worktree. Ask CheckUnsaved first.
func (w *Worker) Delete(c *config.Config, keepWorktree bool) error {
	if !keepWorktree {
		if err := w.removeWorktree(); err != nil {
			return err
		}
	}
	return w.Remove(c)
}
