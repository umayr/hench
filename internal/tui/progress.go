package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/umayr/hench/internal/acp"
	"github.com/umayr/hench/internal/transcript"
	"github.com/umayr/hench/internal/worker"
)

// Progress sums up a turn from its log, short enough for a lead to ask for often.
type Progress struct {
	Name    string       `json:"name"`
	Turn    int          `json:"turn"`
	State   worker.State `json:"state"`
	Reason  string       `json:"reason"`
	TookMS  int64        `json:"took_ms"`
	QuietMS int64        `json:"quiet_ms,omitempty"` // Since the agent last did or said anything.
	Calls   int          `json:"calls"`
	Failed  int          `json:"failed"`
	Now     string       `json:"now,omitempty"`
	NowMS   int64        `json:"now_ms,omitempty"`
	Message string       `json:"last_message,omitempty"`
	Asks    string       `json:"question,omitempty"`
	Usage   *acp.Usage   `json:"usage,omitempty"`
}

// ProgressOf reads how the worker's current turn goes.
func ProgressOf(w *worker.Worker) (Progress, error) {
	// Asked first, so that the log is complete when the turn has ended.
	r, err := w.Status(w.Turn)
	if err != nil {
		return Progress{}, err
	}
	p := Progress{Name: w.Name, Turn: w.Turn, State: r.State, Reason: r.Reason, TookMS: r.DurationMS, Usage: r.Usage, Asks: r.Question}
	seen := transcript.NewWatch(w)
	seen.Read()
	t, first, last := &seen.Transcript, seen.First, seen.Last
	if r.State != worker.Running {
		t.End()
	}
	now := time.Now().UnixMilli()
	for call := range t.EachCall() {
		p.Calls++
		if call.State() == transcript.Failed {
			p.Failed++
		}
	}
	p.Message = oneLine(t.LastMessage(), 300)
	if r.State != worker.Running || first == 0 {
		return p, nil
	}
	p.TookMS, p.QuietMS = now-first, now-last
	if current := t.Current(); current != nil {
		p.Now = painter{cwd: w.Cwd}.step(current, 160)
		p.NowMS = now - seen.Began[current]
	}
	return p, nil
}

// Silence adds to "still running" how long the worker has been silent and in what,
// once that's a minute. Until then it's empty.
func (p Progress) Silence() string {
	silent := time.Duration(p.QuietMS) * time.Millisecond
	if silent < time.Minute {
		return ""
	}
	in := "thinking"
	if p.Now != "" {
		in = "in " + p.Now
	}
	return fmt.Sprintf(", quiet for %s, %s", shortTime(silent), in)
}

// String is the progress in two or three lines.
func (p Progress) String() string {
	ms := func(n int64) string { return shortTime(time.Duration(n) * time.Millisecond) }
	head := fmt.Sprintf("%s: %s", p.Name, p.Reason)
	if p.State == worker.Running {
		head = fmt.Sprintf("%s: running for %s", p.Name, ms(p.TookMS))
	} else if p.State == worker.Asking {
		head += " after " + ms(p.TookMS)
	} else if p.TookMS > 0 {
		head += " in " + ms(p.TookMS)
	}
	if p.Calls > 0 {
		head += fmt.Sprintf(" · %d tool call", p.Calls)
		if p.Calls > 1 {
			head += "s"
		}
		if p.Failed > 0 {
			head += fmt.Sprintf(", %d failed", p.Failed)
		}
	}
	if p.Usage != nil {
		head += " · " + p.Usage.String()
	}
	lines := []string{head}
	if p.Now != "" {
		lines = append(lines, fmt.Sprintf("now, for %s: %s", ms(p.NowMS), p.Now))
	} else if p.State == worker.Running {
		lines = append(lines, "now: thinking, quiet for "+ms(p.QuietMS))
	}
	if p.Asks != "" {
		lines = append(lines, "question: "+oneLine(p.Asks, 300))
	} else if p.Message != "" {
		lines = append(lines, "last message: "+p.Message)
	}
	return strings.Join(lines, "\n")
}

// count is a number in five columns at most, as `950`, `120k`, `9.1M` or `214M`.
func count(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 999_500:
		return fmt.Sprintf("%dk", (n+500)/1000)
	case n < 9_950_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	}
	return fmt.Sprintf("%dM", (n+500_000)/1_000_000)
}

// step names a call and what it does.
func (p painter) step(call *transcript.Item, width int) string {
	return oneLine(strings.TrimSuffix(toolName(call.Name)+": "+p.about(call), ": "), width)
}

// oneLine is text on one line, for a terminal or a list to show.
func oneLine(text string, width int) string {
	return cut(strings.TrimSpace(spaces.ReplaceAllString(clean(text), " ")), width)
}
