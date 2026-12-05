package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kybernata/ky/application"
)

// Document retains the origin of captured instruction or reference text.
type Document struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Source string `json:"source"`
	Path   string `json:"path,omitempty"`
}

// Composition is frozen once per work run, including its reference documents.
type Composition struct {
	Instructions Document   `json:"instructions"`
	Documents    []Document `json:"documents,omitempty"`
}

// ToolRegistration keeps the advertised function and its handler together.
type ToolRegistration struct {
	Definition json.RawMessage
	Run        func(context.Context, application.Call) (string, error)
}

// ConfigureTools installs extra tools before any work starts. Built-in names
// from either messaging backend are reserved; callers cannot replace them.
func (e *Engine) ConfigureTools(tools []ToolRegistration) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.started || e.closed {
		return errors.New("configure tools before starting work")
	}
	reserved := map[string]bool{}
	for _, definition := range append(ToolDefinitions(), portToolDefinitions()...) {
		var tool struct {
			Function struct{ Name string } `json:"function"`
		}
		if err := json.Unmarshal(definition, &tool); err != nil {
			return err
		}
		reserved[tool.Function.Name] = true
	}
	registered := make(map[string]ToolRegistration, len(tools))
	for _, tool := range tools {
		var definition struct {
			Type     string `json:"type"`
			Function struct {
				Name       string                `json:"name"`
				Parameters struct{ Type string } `json:"parameters"`
			} `json:"function"`
		}
		if err := json.Unmarshal(tool.Definition, &definition); err != nil {
			return fmt.Errorf("invalid tool definition: %w", err)
		}
		name := definition.Function.Name
		if definition.Type != "function" || strings.TrimSpace(name) == "" || definition.Function.Parameters.Type != "object" || tool.Run == nil {
			return errors.New("tools require a function name, object parameter schema and handler")
		}
		if reserved[name] {
			return fmt.Errorf("duplicate or reserved tool name %q", name)
		}
		reserved[name] = true
		tool.Definition = append(json.RawMessage(nil), tool.Definition...)
		registered[name] = tool
	}
	e.extraTools = registered
	e.extraDefinitions = nil
	for _, tool := range tools {
		e.extraDefinitions = append(e.extraDefinitions, append(json.RawMessage(nil), tool.Definition...))
	}
	e.configureToolDefinitions()
	return nil
}

// configureToolDefinitions is called with the engine lock held. Compose after
// backend selection so neither a backend nor a private tool erases the other.
func (e *Engine) configureToolDefinitions() {
	definitions := ToolDefinitions()
	if e.MessagingPort != "" {
		definitions = portToolDefinitions()
	}
	e.Provider.Tools = append(definitions, e.extraDefinitions...)
}
