package factory

import (
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
)

func TestNewSelectsBackend(t *testing.T) {
	cases := map[string]string{
		"":                       "claudecode",
		config.BackendOpenCode:   "opencode",
		config.BackendClaudeCode: "claudecode",
	}
	for backend, want := range cases {
		ag, err := New(config.Agent{Backend: backend}, nil)
		if err != nil {
			t.Fatalf("backend %q: %v", backend, err)
		}
		if got := ag.Name(); got != want {
			t.Fatalf("backend %q: name = %q, want %q", backend, got, want)
		}
	}
	if _, err := New(config.Agent{Backend: "unknown"}, nil); err == nil {
		t.Fatal("expected an error for an unknown backend")
	}
}
