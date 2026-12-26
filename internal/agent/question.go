package agent

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/proc"
)

// howToAsk is sent with a worker's first brief, whichever agent it is, unless the
// answer has to be JSON, which has no room for a question.
const howToAsk = `No one is at the keyboard. If you can't finish without a decision or a fact that only whoever wrote this has, do what you can without it, then end your last message with a line that starts with "QUESTION:" and asks for it. The answer comes as your next message.`

// explain adds to a worker's first brief what every worker needs to know.
func (t *turn) explain(c *config.Config) error {
	if !t.fresh {
		return nil
	}
	var more string
	if t.Schema == nil {
		more = "\n\n" + howToAsk
	}
	if c.Heavy > 0 {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		more += "\n\n" + fmt.Sprintf(howToHeavy, proc.Quote(self))
	}
	if more == "" {
		return nil
	}
	brief, err := os.ReadFile(t.files.Brief)
	if err != nil {
		return err
	}
	t.files.Brief += ".sent"
	return os.WriteFile(t.files.Brief, []byte(strings.TrimSpace(string(brief))+more+"\n"), 0o600)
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

// howToHeavy is sent with a worker's first brief. Workers don't see each other, so
// each would otherwise use the machine as if it were alone.
const howToHeavy = `Others share this machine. Put ` + "`%s heavy`" + ` in front of every command that builds, compiles, tests or runs a browser, small ones too, such as ` + "`%[1]s heavy go test ./...`" + `. It waits until few enough run, so give such a command the longest timeout you can. It doesn't go before a command that has a queue of its own, such as one that sends the work to another machine: it would hold a place here while it waits there.`
