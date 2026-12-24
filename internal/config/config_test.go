package config

import (
	"testing"
	"time"

	"github.com/umayr/hench/internal/rig"
)

func TestDurations(t *testing.T) {
	for text, want := range map[string]time.Duration{"1h30m": 90 * time.Minute, "1.5s": 1500 * time.Millisecond, "14d": 14 * 24 * time.Hour} {
		if got, err := ParseDuration(text); err != nil || got != want {
			t.Errorf("%s: %v %v", text, got, err)
		}
	}
	for _, text := range []string{"", "soon", "5", "-1s"} {
		if _, err := ParseDuration(text); err == nil {
			t.Errorf("%q passed", text)
		}
	}
}

func TestAppIsTheAgentUnlessSet(t *testing.T) {
	c := &Config{Agents: map[string]Agent{"claude-acp": {ACP: "x", App: "claude-code"}, "codex": {ACP: "x"}}}
	for agent, app := range map[string]string{"claude": "claude-code", "pi": "pi", "codex": "codex", "claude-acp": "claude-code"} {
		rig.Equal(t, c.App(agent), app)
	}
	c = Default()
	c.Agents = map[string]Agent{"pi": {App: "not a name"}}
	rig.Equal(t, c.check() != nil, true)
}
