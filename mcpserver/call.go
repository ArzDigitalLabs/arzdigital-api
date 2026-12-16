package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *Server) handler(t *tool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start := time.Now()
		res, status := s.call(ctx, t, req)
		if s.opts.OnToolCall != nil {
			s.opts.OnToolCall(t.op.ID, status, time.Since(start))
		}
		return res, nil
	}
}

func toolError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// call runs one tool call and returns its result and the metrics status.
func (s *Server) call(ctx context.Context, t *tool, req *mcp.CallToolRequest) (*mcp.CallToolResult, string) {
	var hdr http.Header
	if req.Extra != nil {
		hdr = req.Extra.Header
	}
	key, ok := apiKey(hdr)
	if !ok && hdr == nil {
		// Not over HTTP: the key is the one this process was started with.
		key, ok = s.opts.APIKey, s.opts.APIKey != ""
	}
	if !ok {
		return toolError(`No API key. Send it as "Authorization: Bearer <key>" in the MCP client's configuration.`), "invalid"
	}
	target, headers, err := s.request(t, req.Params.Arguments)
	if err != nil {
		return toolError(err.Error() + " Nothing was sent and nothing was charged."), "invalid"
	}

	ctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return toolError("Could not build the request: " + err.Error()), "invalid"
	}
	out.Header = headers
	out.Header.Set("X-API-Key", key)
	out.Header.Set("Accept", "application/json")
	out.Header.Set("User-Agent", s.opts.UserAgent)
	if s.opts.Prepare != nil {
		s.opts.Prepare(out, hdr)
	}

	resp, err := s.opts.Client.Do(out)
	if err != nil {
		s.opts.Log.Warn("mcp: API call failed", "tool", t.op.ID, "err", err)
		return toolError("The Data API did not answer (" + callErr(err) + "). If this keeps happening, call getKeyInfo to see whether the call was charged."), "unreachable"
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, s.opts.MaxResponseBytes+1))
	if err != nil {
		return toolError("The Data API's answer was cut off (" + callErr(err) + "). Call getKeyInfo to see whether the call was charged."), "unreachable"
	}
	if int64(len(body)) > s.opts.MaxResponseBytes {
		return toolError(fmt.Sprintf("The answer is larger than %d bytes. Ask for less, with a smaller limit or window.", s.opts.MaxResponseBytes)), strconv.Itoa(resp.StatusCode)
	}

	meta := creditsText(resp)
	if resp.StatusCode != http.StatusOK {
		text := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(body))
		if resp.StatusCode == http.StatusUnauthorized {
			text += "\n" + refusedKey(hdr)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{
			&mcp.TextContent{Text: text},
			&mcp.TextContent{Text: meta},
		}}, strconv.Itoa(resp.StatusCode)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: string(body)},
		&mcp.TextContent{Text: meta},
	}}, "200"
}

// refusedKey says where the key the API refused came from.
func refusedKey(hdr http.Header) string {
	from := `The key sent as "Authorization: Bearer <key>" in the MCP client's configuration`
	if hdr == nil {
		from = "The key this server was started with"
	}
	return from + " was refused. Check it in https://console.arzdigital.com/keys."
}

func callErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "connection failed"
}

// creditsText reports the API's credit and limit headers in one line.
func creditsText(resp *http.Response) string {
	h := resp.Header
	var parts []string
	if v := h.Get("X-Credits-Charged"); v != "" {
		parts = append(parts, "Credits charged: "+v)
	} else {
		parts = append(parts, "Credits charged: 0")
	}
	if v := h.Get("X-Credits-Remaining"); v != "" {
		parts = append(parts, "Credits remaining: "+v)
	}
	if rem, lim := h.Get("X-RateLimit-Remaining"), h.Get("X-RateLimit-Limit"); rem != "" && lim != "" {
		parts = append(parts, "Requests left this minute: "+rem+" of "+lim)
	}
	if v := h.Get("Retry-After"); v != "" {
		parts = append(parts, "Retry after: "+v+" s")
	}
	if v := h.Get("X-Request-Id"); v != "" {
		parts = append(parts, "Request id: "+v)
	}
	return strings.Join(parts, ". ") + "."
}

// request builds the API URL and headers from the tool arguments. It checks
// only what it needs to build a URL; the API validates the values and answers
// 1001, uncharged, for a bad one.
func (s *Server) request(t *tool, raw json.RawMessage) (string, http.Header, error) {
	args := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			return "", nil, errors.New("The arguments are not a JSON object.")
		}
	}
	path := t.op.Path
	query := url.Values{}
	headers := http.Header{}
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		p, ok := t.args[name]
		if !ok {
			return "", nil, fmt.Errorf("Unknown argument %q.", name)
		}
		var v string
		if p.List != nil {
			// The API checks the values; this only joins them the way it reads them.
			list, ok := stringList(args[name])
			if !ok {
				return "", nil, fmt.Errorf("Argument %q must be an array of strings.", name)
			}
			v = strings.Join(list, ",")
		} else {
			s, ok := scalar(args[name])
			if !ok {
				return "", nil, fmt.Errorf("Argument %q must be a string, number or boolean.", name)
			}
			v = s
		}
		switch p.In {
		case "path":
			if v == "" || v == "." || v == ".." {
				return "", nil, fmt.Errorf("Argument %q may not be %q.", name, v)
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(v))
		case "query":
			query.Set(p.Name, v)
		case "header":
			if !validHeaderValue(v) {
				return "", nil, fmt.Errorf("Argument %q may not contain control characters.", name)
			}
			headers.Set(p.Name, v)
		}
	}
	for name, p := range t.args {
		if p.Required {
			if _, ok := args[name]; !ok {
				return "", nil, fmt.Errorf("Argument %q is required.", name)
			}
		}
	}
	target := s.opts.BaseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return target, headers, nil
}

// validHeaderValue accepts what Go's transport sends: no control bytes but tab.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

// stringList reads a list argument: a JSON array of strings, or one string that
// already separates the values with commas, which some clients send. A value
// in an array may not hold a comma, since the API splits on commas.
func stringList(v any) ([]string, bool) {
	switch x := v.(type) {
	case string:
		return []string{x}, true
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok || strings.Contains(s, ",") {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}
