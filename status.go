package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// progress sums up a turn from its log, short enough for a lead to ask for often.
type progress struct {
	Name    string `json:"name"`
	Turn    int    `json:"turn"`
	State   string `json:"state"`
	Reason  string `json:"reason"`
	TookMS  int64  `json:"took_ms"`
	QuietMS int64  `json:"quiet_ms,omitempty"` // Since the agent last did or said anything.
	Calls   int    `json:"calls"`
	Failed  int    `json:"failed"`
	Now     string `json:"now,omitempty"`
	NowMS   int64  `json:"now_ms,omitempty"`
	Message string `json:"last_message,omitempty"`
	Asks    string `json:"question,omitempty"`
	Usage   *usage `json:"usage,omitempty"`
}

// watch reads what the worker does in its current turn, and when, as its log grows.
type watch struct {
	transcript  transcript
	log         tail
	first, last int64 // When the first and last update came.
	began       map[*item]int64
}

func newWatch(w *worker) *watch {
	return &watch{log: tail{path: w.files(w.Turn).log}, began: map[*item]int64{}}
}

func (s *watch) read() {
	s.log.each(func(line []byte) {
		var n notification
		if json.Unmarshal(line, &n) != nil {
			return
		}
		s.transcript.add(n.Params.Update)
		if n.Params.Meta != nil {
			s.last = n.Params.Meta.At
		}
		if s.first == 0 {
			s.first = s.last
		}
		if call := s.transcript.latest; call != nil && s.began[call] == 0 {
			s.began[call] = s.last
		}
	})
}

func (w *worker) progress() (progress, error) {
	// Asked first, so that the log is complete when the turn has ended.
	r, err := w.status(w.Turn)
	if err != nil {
		return progress{}, err
	}
	p := progress{Name: w.Name, Turn: w.Turn, State: r.State, Reason: r.Reason, TookMS: r.DurationMS, Usage: r.Usage, Asks: r.Question}
	seen := newWatch(w)
	seen.read()
	t, first, last := &seen.transcript, seen.first, seen.last
	if r.State != "running" {
		t.end()
	}
	now := time.Now().UnixMilli()
	for call := range t.eachCall() {
		p.Calls++
		if call.state() == failed {
			p.Failed++
		}
	}
	p.Message = oneLine(t.lastMessage(), 300)
	if r.State != "running" || first == 0 {
		return p, nil
	}
	p.TookMS, p.QuietMS = now-first, now-last
	if current := t.current(); current != nil {
		p.Now = painter{cwd: w.Cwd}.step(current)
		p.NowMS = now - seen.began[current]
	}
	return p, nil
}

// oneLine is text on one line, for a terminal or a list to show.
func oneLine(text string, width int) string {
	return cut(strings.TrimSpace(spaces.ReplaceAllString(clean(text), " ")), width)
}

// step names a call and what it does.
func (p painter) step(call *item) string {
	return oneLine(strings.TrimSuffix(toolName(call.name)+": "+p.about(call), ": "), 160)
}

func (p progress) String() string {
	ms := func(n int64) string { return shortTime(time.Duration(n) * time.Millisecond) }
	head := fmt.Sprintf("%s: %s", p.Name, p.Reason)
	if p.State == "running" {
		head = fmt.Sprintf("%s: running for %s", p.Name, ms(p.TookMS))
	} else if p.State == "asking" {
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
	} else if p.State == "running" {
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

// String says how many tokens were sent and written, as `120k tokens, 93% cached`.
func (u *usage) String() string {
	total := u.Input + u.Output
	text := fmt.Sprintf("%d tokens", total)
	if total >= 10_000_000 {
		text = fmt.Sprintf("%dM tokens", (total+500_000)/1_000_000)
	} else if total >= 1000 {
		text = fmt.Sprintf("%dk tokens", (total+500)/1000)
	}
	if u.Input > 0 {
		text += fmt.Sprintf(", %d%% cached", u.Cached*100/u.Input)
	}
	return text
}
