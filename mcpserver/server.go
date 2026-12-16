// Package mcpserver is a Model Context Protocol server for the ArzDigital Data
// API. It offers every operation of the API as a tool.
//
// A tool call is one GET to the API with the caller's own key. The API checks
// the key, the limits and the values, and charges the credits; this package
// only translates between MCP and HTTP. It keeps no state.
package mcpserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultBaseURL is the production API.
const DefaultBaseURL = "https://api.arzdigital.com"

// Options configures the server. The zero value serves the production API to
// callers who each send their own key.
type Options struct {
	// BaseURL is the API's base URL; empty means DefaultBaseURL. A tool call
	// goes to BaseURL + the operation's path.
	BaseURL string
	// Timeout bounds one call to the API; 0 means 25 seconds.
	Timeout time.Duration
	// MaxResponseBytes bounds the body read from the API; 0 means 32 MiB.
	MaxResponseBytes int64
	Version          string
	Log              *slog.Logger
	// Client is the HTTP client for API calls; nil means a default one that
	// follows no redirects.
	Client *http.Client

	// APIKey is used for calls that arrive without HTTP headers, which is how
	// a local client over stdio calls. Handler never uses it: over HTTP every
	// caller sends their own key.
	APIKey string
	// UserAgent is sent to the API; empty means arzdigital-mcp/<Version>.
	UserAgent string
	// Prepare, when set, may change a request just before it is sent to the
	// API. in holds the headers the MCP client sent, and is nil over stdio.
	Prepare func(out *http.Request, in http.Header)
	// OnToolCall, when set, is called after every tool call. status is the
	// API's HTTP status, "unreachable" when the API did not answer, or
	// "invalid" when nothing was sent.
	OnToolCall func(tool, status string, took time.Duration)
	// OnRequest, when set, is called after every HTTP request to Handler.
	OnRequest func(method string, status int)
}

// Server is the MCP server with one tool per operation.
type Server struct {
	opts  Options
	sdk   *mcp.Server
	tools []*tool
}

const instructions = `ArzDigital Data API: crypto, Iranian exchange, gold and global market data.
Every tool is one GET endpoint of https://api.arzdigital.com/v1 and costs credits from the caller's plan, as each tool's description says; getKeyInfo is free and shows the balance and limits.
Assets, exchanges, wallets and gold platforms are addressed by slug (bitcoin, wallex), never by numeric id. Use listAssets with search to find a slug.
Prefer small limit values: a page of up to 100 rows costs 1 credit, and every row returned goes into your context.
Each result has two text blocks: the JSON body exactly as the API returns it, then the credits charged and remaining.`

// New builds the server. It fails on an operation it cannot express as a tool.
func New(ops []Operation, opts Options) (*Server, error) {
	if opts.BaseURL == "" {
		opts.BaseURL = DefaultBaseURL
	}
	if u, err := url.Parse(opts.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("mcpserver: base URL %q is not an http(s) URL", opts.BaseURL)
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	if opts.Timeout <= 0 {
		opts.Timeout = 25 * time.Second
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = 32 << 20
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.UserAgent == "" {
		opts.UserAgent = "arzdigital-mcp/" + opts.Version
	}
	if opts.Client == nil {
		opts.Client = &http.Client{
			Timeout: opts.Timeout,
			// The API never redirects; a redirect would carry the key elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConnsPerHost: 64,
				MaxConnsPerHost:     128,
				IdleConnTimeout:     90 * time.Second,
			},
		}
	}

	s := &Server{opts: opts}
	s.sdk = mcp.NewServer(&mcp.Implementation{
		Name:       "arzdigital-data-api",
		Title:      "ArzDigital Data API",
		Version:    opts.Version,
		WebsiteURL: "https://console.arzdigital.com/docs/mcp",
	}, &mcp.ServerOptions{Instructions: instructions, Logger: quiet(opts.Log)})

	ops = slices.Clone(ops)
	slices.SortFunc(ops, func(a, b Operation) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]bool{}
	for _, op := range ops {
		if seen[op.ID] {
			return nil, fmt.Errorf("mcpserver: operation %s is listed twice", op.ID)
		}
		seen[op.ID] = true
		t, err := buildTool(op)
		if err != nil {
			return nil, fmt.Errorf("mcpserver: %s: %w", op.ID, err)
		}
		s.tools = append(s.tools, t)
		s.sdk.AddTool(t.def, s.handler(t))
	}
	return s, nil
}

// Tools returns the tool definitions, sorted by name.
func (s *Server) Tools() []*mcp.Tool {
	out := make([]*mcp.Tool, len(s.tools))
	for i, t := range s.tools {
		out[i] = t.def
	}
	return out
}

// Run serves one client over t, such as mcp.StdioTransport, until the client
// leaves or ctx ends. Calls use Options.APIKey.
func (s *Server) Run(ctx context.Context, t mcp.Transport) error { return s.sdk.Run(ctx, t) }

// maxRequestBytes bounds one JSON-RPC message over HTTP.
const maxRequestBytes = 1 << 20

// Handler serves the Streamable HTTP transport, stateless and with JSON
// responses (no server-sent events, which some proxies buffer). A request
// without a key is refused with 401 before it reaches the SDK.
func (s *Server) Handler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.sdk }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		Logger:              quiet(s.opts.Log),
		MaxRequestBodyBytes: maxRequestBytes,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if s.opts.OnRequest != nil {
			defer func() { s.opts.OnRequest(r.Method, rec.status) }()
		}
		if _, ok := apiKey(r.Header); !ok {
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(rec, `{"error":"Send your Data API key as \"Authorization: Bearer <key>\". Keys are made in https://console.arzdigital.com/keys."}`)
			return
		}
		// One JSON-RPC message per request: a batch (older protocol versions)
		// would let one POST fan out into many API calls.
		if r.Method == http.MethodPost && r.Body != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
			if err != nil {
				rec.WriteHeader(http.StatusBadRequest)
				return
			}
			if t := bytes.TrimLeft(body, " \t\r\n"); len(t) > 0 && t[0] == '[' {
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(rec, `{"error":"JSON-RPC batches are not accepted: send one message per request."}`)
				return
			}
			r = r.Clone(r.Context())
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		h.ServeHTTP(rec, r)
	})
}

// apiKey reads the caller's key: "Authorization: Bearer <key>", which MCP
// clients send, or the API's own X-API-Key header. The API decides whether the
// key is valid.
func apiKey(h http.Header) (string, bool) {
	if v := strings.TrimSpace(h.Get("Authorization")); v != "" {
		if scheme, token, ok := strings.Cut(v, " "); ok && strings.EqualFold(scheme, "Bearer") {
			if token = strings.TrimSpace(token); token != "" {
				return token, true
			}
		}
	}
	if v := strings.TrimSpace(h.Get("X-API-Key")); v != "" {
		return v, true
	}
	return "", false
}

// quiet passes the SDK's warnings and errors on, not its per-request info
// lines: a stateless server opens and closes a session on every request.
func quiet(l *slog.Logger) *slog.Logger { return slog.New(minLevel{l.Handler(), slog.LevelWarn}) }

type minLevel struct {
	slog.Handler
	min slog.Level
}

func (h minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.Handler.Enabled(ctx, l)
}

func (h minLevel) WithAttrs(a []slog.Attr) slog.Handler {
	return minLevel{h.Handler.WithAttrs(a), h.min}
}
func (h minLevel) WithGroup(n string) slog.Handler { return minLevel{h.Handler.WithGroup(n), h.min} }

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
