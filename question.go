package main

import (
	"os"
	"regexp"
	"strings"
)

// howToAsk is sent with a worker's first brief, whichever agent it is.
const howToAsk = `No one is at the keyboard. If you can't finish without a decision or a fact that only whoever wrote this has, do what you can without it, then end your last message with a line that starts with "QUESTION:" and asks for it. The answer comes as your next message.`

// explain adds to a worker's first brief how to ask something. An answer that has to
// be JSON has no room for a question.
func (t *turn) explain() error {
	if !t.fresh || t.Schema != nil {
		return nil
	}
	brief, err := os.ReadFile(t.files.brief)
	if err != nil {
		return err
	}
	t.files.brief += ".sent"
	return os.WriteFile(t.files.brief, []byte(strings.TrimSpace(string(brief))+"\n\n"+howToAsk+"\n"), 0o600)
}

// Agents may set the word in bold.
var question = regexp.MustCompile(`(?m)^[ \t*_#>-]*QUESTION:[ \t*_]*`)

// questionIn is what a report asks at its end, or empty.
func questionIn(report string) string {
	all := question.FindAllStringIndex(report, -1)
	if all == nil {
		return ""
	}
	return strings.TrimSpace(report[all[len(all)-1][1]:])
}

// answered says whether the worker was sent a message after this turn.
func (w *worker) answered(turn int) bool { return isFile(w.files(turn + 1).brief) }
