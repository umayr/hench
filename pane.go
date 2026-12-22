package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// opener is the command that opens a pane in the terminal the lead runs in.
func (p paneConfig) opener() string {
	switch {
	case p.Open != "auto":
		return p.Open
	case os.Getenv("REX_BLOCK") != "":
		return p.Rex
	case os.Getenv("HC_TERMINAL_ID") != "":
		return p.Herdr
	case os.Getenv("TMUX") != "":
		return p.Tmux
	}
	return ""
}

// openPane shows a turn in a pane of its own, if there's a terminal to open one in.
// It returns what the terminal calls the pane.
func (c *config) openPane(w *worker) (string, error) {
	open := c.Pane.opener()
	if open == "" {
		return "", nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	view := strings.Join([]string{quote(self), "_view", quote(w.dir), strconv.Itoa(w.Turn)}, " ")
	command := strings.NewReplacer("{name}", quote(w.Name), "{cwd}", quote(w.Cwd), "{view}", view).Replace(open)
	out, err := exec.Command("/bin/sh", "-c", command).Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) && len(failed.Stderr) > 0 {
		return "", errors.New(strings.TrimSpace(string(failed.Stderr)))
	}
	return paneID(out), err
}

// paneID finds the new pane's id in what the command printed: Rex's or hc's JSON, or
// the line itself.
func paneID(out []byte) string {
	var printed struct {
		Blocks  []string `json:"block_ids"`
		Address string   `json:"address"`
	}
	if json.Unmarshal(out, &printed) == nil {
		if len(printed.Blocks) > 0 {
			return printed.Blocks[0]
		}
		return printed.Address
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}

// quote makes text one word for the shell.
func quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}
