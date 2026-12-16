package mcpserver

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tool is one operation as an MCP tool.
type tool struct {
	op   Operation
	args map[string]Param // argument name -> parameter
	def  *mcp.Tool
}

// argName is the tool argument for a parameter: the name itself for path and
// query parameters, and a snake_case form for headers (Accept-Language ->
// accept_language), since a header name is not a natural argument name.
func argName(p Param) string {
	if p.In == "header" {
		return strings.ReplaceAll(strings.ToLower(p.Name), "-", "_")
	}
	return p.Name
}

func buildTool(op Operation) (*tool, error) {
	// The path is appended to the base URL. Without its slash it would extend
	// the host name, and the caller's key would go to another host.
	if !strings.HasPrefix(op.Path, "/") {
		return nil, fmt.Errorf("path %q does not start with /", op.Path)
	}
	t := &tool{op: op, args: map[string]Param{}}
	props := map[string]any{}
	var required []string
	for _, p := range op.Params {
		switch p.In {
		case "path", "query", "header":
		default:
			return nil, fmt.Errorf("parameter %s is in %q, which a tool cannot send", p.Name, p.In)
		}
		name := argName(p)
		if _, dup := t.args[name]; dup {
			return nil, fmt.Errorf("two parameters map to the argument %q", name)
		}
		t.args[name] = p
		schema, err := paramSchema(p)
		if err != nil {
			return nil, fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		props[name] = schema
		if p.Required {
			required = append(required, name)
		}
	}
	input := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		input["required"] = required
	}
	openWorld, notDestructive := true, false
	t.def = &mcp.Tool{
		Name:        op.ID,
		Title:       op.Summary,
		Description: describe(op),
		InputSchema: input,
		Annotations: &mcp.ToolAnnotations{
			Title:           op.Summary,
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &notDestructive,
			OpenWorldHint:   &openWorld,
		},
	}
	if !validName(op.ID) {
		return nil, fmt.Errorf("operation id %q is not a valid tool name", op.ID)
	}
	return t, nil
}

// validName follows the MCP tool name rule: 1 to 128 of A-Z a-z 0-9 _ - .
func validName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		ok := r == '_' || r == '-' || r == '.' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// paramSchema is the JSON schema of one argument, with enum and default values
// typed like the parameter.
func paramSchema(p Param) (map[string]any, error) {
	typ := p.Type
	switch typ {
	case "string", "integer", "boolean", "number":
	case "array":
		if p.List == nil {
			return nil, fmt.Errorf("array %q has no list rules", p.Name)
		}
		items := map[string]any{"type": "string", "minLength": 1}
		if p.List.Pattern != "" {
			items["pattern"] = p.List.Pattern
		}
		s := map[string]any{"type": "array", "items": items, "minItems": p.List.MinItems, "maxItems": p.List.MaxItems}
		if p.Description != "" {
			s["description"] = p.Description
		}
		return s, nil
	default:
		return nil, fmt.Errorf("type %q is not supported", typ)
	}
	s := map[string]any{"type": typ}
	if p.Description != "" {
		s["description"] = p.Description
	} else if p.In == "header" {
		s["description"] = "Sent as the " + p.Name + " header."
	}
	if len(p.Enum) > 0 {
		vals := make([]any, 0, len(p.Enum))
		for _, e := range p.Enum {
			v, err := typed(typ, e)
			if err != nil {
				return nil, fmt.Errorf("enum value %q: %w", e, err)
			}
			vals = append(vals, v)
		}
		s["enum"] = vals
	}
	if p.Default != "" {
		v, err := typed(typ, p.Default)
		if err != nil {
			return nil, fmt.Errorf("default %q: %w", p.Default, err)
		}
		s["default"] = v
	}
	if p.Min != nil {
		s["minimum"] = *p.Min
	}
	if p.Max != nil {
		s["maximum"] = *p.Max
	}
	if p.MinLength > 0 && typ == "string" {
		s["minLength"] = p.MinLength
	}
	return s, nil
}

func typed(typ, v string) (any, error) {
	switch typ {
	case "integer":
		return strconv.ParseInt(v, 10, 64)
	case "number":
		return strconv.ParseFloat(v, 64)
	case "boolean":
		return strconv.ParseBool(v)
	}
	return v, nil
}

// describe is the tool description: the operation's text, then what the call
// costs and the parameter rules the API enforces.
func describe(op Operation) string {
	var b strings.Builder
	b.WriteString(op.Summary)
	if op.Summary != "" && !strings.HasSuffix(op.Summary, ".") {
		b.WriteString(".")
	}
	if op.Description != "" {
		b.WriteString("\n\n")
		b.WriteString(op.Description)
	}
	if op.Cost != "" {
		b.WriteString("\n\n")
		b.WriteString(op.Cost)
	}
	if len(op.ExactlyOne) > 0 {
		alts := make([]string, len(op.ExactlyOne))
		for i, group := range op.ExactlyOne {
			names := make([]string, len(group))
			for j, n := range group {
				names[j] = "`" + n + "`"
			}
			alts[i] = strings.Join(names, " + ")
		}
		b.WriteString("\nSend exactly one of: " + strings.Join(alts, ", or ") + " (names joined by + go together).")
	}
	if op.WindowPoints > 0 {
		fmt.Fprintf(&b, "\nA `from` to `to` window may span at most %d intervals.", op.WindowPoints)
	}
	if op.HistoryDepth {
		b.WriteString("\nA window older than the plan's history depth is refused with error 1007, never truncated.")
	}
	fmt.Fprintf(&b, "\nEndpoint: GET %s", op.Path)
	return b.String()
}
