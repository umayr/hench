package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/umayr/hench/internal/worker"
)

const noMatch = "no answer matching the schema"

func compileSchema(schema json.RawMessage) (*jsonschema.Resolved, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(schema, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
}

// withSchema asks for an answer that fits, for agents that have no option for it.
func withSchema(brief string, schema json.RawMessage) string {
	if schema == nil {
		return brief
	}
	return fmt.Sprintf("%s\n\nYour last message must be only JSON, with no other text, that matches this JSON Schema:\n%s\n", brief, schema)
}

// matchSchema finds the JSON in an agent's last message and checks it. It fails the
// result when there is none that fits.
func matchSchema(r *worker.Result, schema json.RawMessage) {
	if schema == nil || !r.OK {
		return
	}
	compiled, err := compileSchema(schema)
	if err != nil {
		r.OK, r.Reason = false, err.Error()
		return
	}
	text := strings.TrimSpace(r.Report)
	first, last := strings.Index(text, "```"), strings.LastIndex(text, "```")
	if !json.Valid([]byte(text)) && first < last {
		// Agents like to put JSON in a code block even so. Its strings can hold ``` too.
		text = strings.TrimSpace(strings.TrimPrefix(text[first+3:last], "json"))
	}
	var value any
	if json.Unmarshal([]byte(text), &value) != nil || compiled.Validate(value) != nil {
		r.OK, r.Reason = false, noMatch
		return
	}
	r.Data = json.RawMessage(text)
}

// CheckSchema fails for what isn't a JSON Schema.
func CheckSchema(schema json.RawMessage) error {
	_, err := compileSchema(schema)
	return err
}
