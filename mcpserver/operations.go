package mcpserver

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Operation is one GET endpoint of the API, offered as one tool.
type Operation struct {
	// ID is the operation's name in the API, and the tool's name.
	ID string `json:"id"`
	// Path is the endpoint's path, with {name} for each path parameter.
	Path        string `json:"path"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
	// Cost says in words what a call costs.
	Cost   string  `json:"cost,omitempty"`
	Params []Param `json:"params,omitempty"`
	// ExactlyOne lists groups of parameters of which exactly one group must be
	// sent, whole.
	ExactlyOne [][]string `json:"exactly_one_of,omitempty"`
	// WindowPoints is the most intervals a from/to window may span, or 0 for
	// no such rule.
	WindowPoints int64 `json:"max_window_points,omitempty"`
	// HistoryDepth marks an operation whose window is limited by the plan's
	// history depth.
	HistoryDepth bool `json:"history_depth,omitempty"`
}

// Param is one request parameter.
type Param struct {
	Name        string `json:"name"`
	In          string `json:"in"` // path, query or header
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Type        string `json:"type"` // string, integer, number, boolean or array
	// Enum and Default are written as text and typed like the parameter in the
	// tool's schema.
	Enum      []string `json:"enum,omitempty"`
	Min       *int64   `json:"min,omitempty"`
	Max       *int64   `json:"max,omitempty"`
	MinLength int      `json:"min_length,omitempty"`
	Default   string   `json:"default,omitempty"`
	// List is set when Type is array: strings sent as one comma-separated value.
	List *List `json:"list,omitempty"`
}

// List holds the rules of an array parameter.
type List struct {
	MinItems int `json:"min_items"`
	MaxItems int `json:"max_items"`
	// Pattern is what each value must match; empty means any non-empty value.
	Pattern string `json:"pattern,omitempty"`
}

//go:embed operations.json
var operationsJSON []byte

// DefaultOperations returns the operations of the ArzDigital Data API as of
// this version of the module.
func DefaultOperations() ([]Operation, error) { return ParseOperations(operationsJSON) }

// ParseOperations reads a JSON array of operations. An unknown field is an
// error, so a misspelled rule is not silently dropped.
func ParseOperations(data []byte) ([]Operation, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var ops []Operation
	if err := dec.Decode(&ops); err != nil {
		return nil, fmt.Errorf("mcpserver: operations: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("mcpserver: operations: more than one JSON value")
	}
	return ops, nil
}
