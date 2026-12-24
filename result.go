package main

import "encoding/json"

// workerState is how a turn stands, as its result and --json have it.
type workerState string

const (
	stateRunning  workerState = "running"
	stateFinished workerState = "finished"
	stateAsking   workerState = "asking" // It ended with a question.
	stateFailed   workerState = "failed"
	stateStopped  workerState = "stopped"
	stateLost     workerState = "lost" // It ended without a result.
)

// result is how a turn ended, or that it hasn't.
type result struct {
	OK         bool            `json:"ok"`
	State      workerState     `json:"state"`
	Reason     string          `json:"reason"`
	Report     string          `json:"report"`
	Question   string          `json:"question,omitempty"` // What it needs to know to go on.
	Data       json.RawMessage `json:"data,omitempty"`
	Denied     []string        `json:"denied"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	Usage      *usage          `json:"usage,omitempty"`
}

func (r result) ended() bool { return r.State != stateRunning }

// text is the report, or its JSON when that was asked for.
func (r result) text() string {
	if r.Data != nil {
		data, _ := json.MarshalIndent(r.Data, "", "  ")
		return string(data)
	}
	return r.Report
}
