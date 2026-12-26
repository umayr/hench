package worker

import (
	"encoding/json"

	"github.com/umayr/hench/internal/acp"
)

// State is how a turn stands, as its result and --json have it.
type State string

const (
	Running  State = "running"
	Finished State = "finished"
	Asking   State = "asking" // It ended with a question.
	Failed   State = "failed"
	Stopped  State = "stopped"
	Lost     State = "lost" // It ended without a result.
)

// Result is how a turn ended, or that it hasn't.
type Result struct {
	OK         bool            `json:"ok"`
	State      State           `json:"state"`
	Reason     string          `json:"reason"`
	Report     string          `json:"report"`
	Question   string          `json:"question,omitempty"` // What it needs to know to go on.
	Data       json.RawMessage `json:"data,omitempty"`
	Denied     []string        `json:"denied"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	Usage      *acp.Usage      `json:"usage,omitempty"`
	// The part of the report that may end in a question, when that isn't all of it.
	Last string `json:"-"`
}

// Ended says whether the turn is over, however it went.
func (r Result) Ended() bool { return r.State != Running }

// Text is the report, or its JSON when that was asked for.
func (r Result) Text() string {
	if r.Data != nil {
		data, _ := json.MarshalIndent(r.Data, "", "  ")
		return string(data)
	}
	return r.Report
}
