// Package agent runs the turns of workers with Claude, Pi or any agent that speaks ACP.
package agent

import (
	"context"

	"github.com/umayr/hench/internal/config"
	"github.com/umayr/hench/internal/worker"
)

// agent is a kind of coding agent: how to run a turn with it.
type agent interface {
	// prepare fills in the worker's model, and refuses what the agent can't do.
	prepare(w *worker.Worker) error
	// run does one turn and says how it ended. It stops the agent when ctx is done.
	run(ctx context.Context, t *turn) worker.Result
}

func newAgent(c *config.Config, name string) (agent, error) {
	settings := c.Agents[name]
	switch {
	case settings.ACP != "":
		return acpAgent{Agent: settings}, nil
	case name == "claude":
		return claudeAgent{Agent: settings}, nil
	case name == "pi":
		return piAgent{Agent: settings}, nil
	}
	return nil, c.UnknownAgent(name)
}

// TakesBudget says whether what a turn of the agent spends can be limited.
func TakesBudget(c *config.Config, name string) bool {
	a, _ := newAgent(c, name)
	_, claude := a.(claudeAgent)
	return claude
}

// Prepare fills in the worker's model for its agent, and refuses what that can't do.
func Prepare(c *config.Config, w *worker.Worker) error {
	a, err := newAgent(c, w.Agent)
	if err != nil {
		return err
	}
	return a.prepare(w)
}
