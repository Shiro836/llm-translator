package agent

import (
	"context"
	"errors"

	"github.com/forsen/llm_translator/internal/llmclient"
)

// ErrTerminal is returned by a tool's Execute to signal the loop should stop.
// It means "task complete" — the tool stashes its structured result on its
// own executor struct for the caller to read after Run returns.
var ErrTerminal = errors.New("terminal")

// Tool is what the model can call during an agent loop.
type Tool interface {
	// Definition returns the tool schema for the LLM API request.
	Definition() llmclient.Tool
	// Execute runs the tool with the given JSON arguments.
	// Returns result text that is sent back to the model.
	// Return ErrTerminal (wrapped or direct) to stop the loop.
	// Return any other error to pass the error message to the model.
	Execute(ctx context.Context, argsJSON string) (string, error)
}

// ToolSet is an ordered collection of tools for one agent run.
type ToolSet struct {
	tools  []Tool
	byName map[string]Tool
}

// NewToolSet creates a ToolSet from the given tools.
func NewToolSet(tools ...Tool) *ToolSet {
	ts := &ToolSet{
		tools:  tools,
		byName: make(map[string]Tool, len(tools)),
	}
	for _, t := range tools {
		ts.byName[t.Definition().Function.Name] = t
	}
	return ts
}

// Definitions returns tool schemas for the LLM API request.
func (ts *ToolSet) Definitions() []llmclient.Tool {
	defs := make([]llmclient.Tool, len(ts.tools))
	for i, t := range ts.tools {
		defs[i] = t.Definition()
	}
	return defs
}

// Get looks up a tool by name.
func (ts *ToolSet) Get(name string) (Tool, bool) {
	t, ok := ts.byName[name]
	return t, ok
}
