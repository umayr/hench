package main

// agent is a kind of coding agent: how to run a turn with it.
type agent interface {
	// prepare fills in the worker's model, and refuses what the agent can't do.
	prepare(w *worker) error
	// run does one turn and says how it ended.
	run(t *turn) result
}

func newAgent(c *config, name string) (agent, error) {
	settings := c.Agents[name]
	switch {
	case settings.ACP != "":
		return acpAgent{settings}, nil
	case name == "claude":
		return claudeAgent{settings}, nil
	case name == "pi":
		return piAgent{settings}, nil
	}
	return nil, c.unknownAgent(name)
}

// prepareWorker fills in the worker's model for its agent, and refuses what that can't do.
func prepareWorker(c *config, w *worker) error {
	a, err := newAgent(c, w.Agent)
	if err != nil {
		return err
	}
	return a.prepare(w)
}
