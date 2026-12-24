package main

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

// result is how a turn ended, or that it hasn't.
type result struct {
	OK         bool            `json:"ok"`
	State      State           `json:"state"`
	Reason     string          `json:"reason"`
	Report     string          `json:"report"`
	Question   string          `json:"question,omitempty"` // What it needs to know to go on.
	Data       json.RawMessage `json:"data,omitempty"`
	Denied     []string        `json:"denied"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	Usage      *acp.Usage      `json:"usage,omitempty"`
}

func (r result) ended() bool { return r.State != Running }

// text is the report, or its JSON when that was asked for.
func (r result) text() string {
	if r.Data != nil {
		data, _ := json.MarshalIndent(r.Data, "", "  ")
		return string(data)
	}
	return r.Report
}
