package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// testOps are made-up operations that cover every kind of parameter and rule.
const testOps = `[
  {"id": "getAsset", "path": "/v1/assets/{slug}", "summary": "One asset", "description": "Everything about one asset.",
   "cost": "Cost: 1 credit per call.",
   "params": [
     {"name": "slug", "in": "path", "required": true, "type": "string", "min_length": 1},
     {"name": "Accept-Language", "in": "header", "type": "string"}]},
  {"id": "listAssets", "path": "/v1/assets", "summary": "Assets.", "cost": "Cost: 1 credit per 100 rows.",
   "params": [
     {"name": "n", "in": "query", "type": "integer", "enum": ["50", "100"], "default": "100"},
     {"name": "limit", "in": "query", "type": "integer", "min": 1, "max": 1000, "description": "Rows to return."},
     {"name": "verified", "in": "query", "type": "boolean"}]},
  {"id": "getPrices", "path": "/v1/prices", "summary": "Prices",
   "params": [{"name": "slugs", "in": "query", "required": true, "type": "array", "list": {"min_items": 1, "max_items": 100, "pattern": "^[a-z0-9-]+$"}}]},
  {"id": "getChart", "path": "/v1/assets/{slug}/chart", "summary": "Chart",
   "exactly_one_of": [["range"], ["from", "to"]], "max_window_points": 1000, "history_depth": true,
   "params": [
     {"name": "slug", "in": "path", "required": true, "type": "string"},
     {"name": "range", "in": "query", "type": "string", "enum": ["1d", "7d"]},
     {"name": "from", "in": "query", "type": "integer"},
     {"name": "to", "in": "query", "type": "integer"}]}
]`

func ops(t *testing.T) []Operation {
	t.Helper()
	o, err := ParseOperations([]byte(testOps))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func newServer(t *testing.T, opts Options) *Server {
	t.Helper()
	s, err := New(ops(t), opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *Server) toolByName(name string) *mcp.Tool {
	for _, t := range s.Tools() {
		if t.Name == name {
			return t
		}
	}
	return nil
}

func props(t *testing.T, tl *mcp.Tool) map[string]any {
	t.Helper()
	if tl == nil {
		t.Fatal("no such tool")
	}
	return tl.InputSchema.(map[string]any)["properties"].(map[string]any)
}

func TestToolsAreTheOperations(t *testing.T) {
	s := newServer(t, Options{})
	var names []string
	for _, tl := range s.Tools() {
		names = append(names, tl.Name)
		if !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s: not marked read-only", tl.Name)
		}
	}
	if want := []string{"getAsset", "getChart", "getPrices", "listAssets"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	if got, want := s.toolByName("getAsset").Description, "One asset.\n\nEverything about one asset.\n\nCost: 1 credit per call.\nEndpoint: GET /v1/assets/{slug}"; got != want {
		t.Fatalf("description:\n%s\nwant:\n%s", got, want)
	}
	chart := s.toolByName("getChart").Description
	for _, want := range []string{"exactly one of: `range`, or `from` + `to`", "at most 1000 intervals", "error 1007"} {
		if !strings.Contains(chart, want) {
			t.Errorf("getChart description lacks %q:\n%s", want, chart)
		}
	}
}

func TestSchemaIsTyped(t *testing.T) {
	s := newServer(t, Options{})
	list := props(t, s.toolByName("listAssets"))
	n := list["n"].(map[string]any)
	if n["type"] != "integer" || n["default"] != int64(100) || !slices.Equal(n["enum"].([]any), []any{int64(50), int64(100)}) {
		t.Fatalf("n = %v", n)
	}
	limit := list["limit"].(map[string]any)
	if limit["minimum"] != int64(1) || limit["maximum"] != int64(1000) || limit["description"] != "Rows to return." {
		t.Fatalf("limit = %v", limit)
	}
	if list["verified"].(map[string]any)["type"] != "boolean" {
		t.Fatalf("verified = %v", list["verified"])
	}
	if req := s.toolByName("getAsset").InputSchema.(map[string]any)["required"].([]string); !slices.Equal(req, []string{"slug"}) {
		t.Fatalf("getAsset required = %v", req)
	}
	if _, ok := props(t, s.toolByName("getAsset"))["accept_language"]; !ok {
		t.Fatal("Accept-Language is not offered as accept_language")
	}
	slugs := props(t, s.toolByName("getPrices"))["slugs"].(map[string]any)
	if slugs["type"] != "array" || slugs["maxItems"] != 100 || slugs["items"].(map[string]any)["pattern"] == nil {
		t.Fatalf("slugs = %v", slugs)
	}
}

func TestOperationsThatCannotBeTools(t *testing.T) {
	for name, doc := range map[string]string{
		"twice":              `[{"id":"a","path":"/a","summary":"A"},{"id":"a","path":"/b","summary":"B"}]`,
		"bad name":           `[{"id":"a b","path":"/a","summary":"A"}]`,
		"path off the host":  `[{"id":"a","path":".example.com/a","summary":"A"}]`,
		"no path":            `[{"id":"a","summary":"A"}]`,
		"cookie parameter":   `[{"id":"a","path":"/a","summary":"A","params":[{"name":"c","in":"cookie","type":"string"}]}]`,
		"one argument twice": `[{"id":"a","path":"/a","summary":"A","params":[{"name":"x_y","in":"query","type":"string"},{"name":"X-Y","in":"header","type":"string"}]}]`,
		"unknown type":       `[{"id":"a","path":"/a","summary":"A","params":[{"name":"o","in":"query","type":"object"}]}]`,
		"array without list": `[{"id":"a","path":"/a","summary":"A","params":[{"name":"o","in":"query","type":"array"}]}]`,
		"untyped default":    `[{"id":"a","path":"/a","summary":"A","params":[{"name":"n","in":"query","type":"integer","default":"x"}]}]`,
	} {
		o, err := ParseOperations([]byte(doc))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := New(o, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseOperationsIsStrict(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown field": `[{"id":"a","path":"/a","summary":"A","exactly_one":[["x"]]}]`,
		"two values":    `[] []`,
		"not a list":    `{}`,
	} {
		if _, err := ParseOperations([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The embedded operations make a working server.
func TestDefaultOperations(t *testing.T) {
	o, err := DefaultOperations()
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(o, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"getKeyInfo", "listAssets", "getAsset"} {
		tl := s.toolByName(name)
		if tl == nil {
			t.Fatalf("no %s", name)
		}
		if !strings.Contains(tl.Description, "Cost: ") {
			t.Errorf("%s: the description has no cost:\n%s", name, tl.Description)
		}
	}
}

// fakeAPI answers like the API and records what it was sent.
type fakeAPI struct {
	mu   sync.Mutex
	reqs []*http.Request
	code int
	body string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r.Clone(context.Background()))
	code, body := f.code, f.body
	f.mu.Unlock()
	if code == 0 {
		code, body = 200, `{"status":"success","data":{"slug":"bitcoin","symbol":"BTC"}}`
	}
	w.Header().Set("X-Credits-Charged", map[bool]string{true: "1", false: "0"}[code == 200])
	w.Header().Set("X-Credits-Remaining", "9999")
	w.Header().Set("X-RateLimit-Limit", "60")
	w.Header().Set("X-RateLimit-Remaining", "59")
	w.Header().Set("X-Request-Id", "req-1")
	if code == 429 {
		w.Header().Set("Retry-After", "7")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body))
}

func (f *fakeAPI) last(t *testing.T) *http.Request {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("the API was not called")
	}
	return f.reqs[len(f.reqs)-1]
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

type headerTransport struct {
	base http.RoundTripper
	h    http.Header
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.h {
		r.Header[k] = v
	}
	return t.base.RoundTrip(r)
}

// connect starts the MCP handler in front of api and returns a client session
// that sends hdr on every request.
func connect(t *testing.T, api http.Handler, hdr http.Header, opts Options) *mcp.ClientSession {
	t.Helper()
	as := httptest.NewServer(api)
	t.Cleanup(as.Close)
	opts.BaseURL, opts.Version = as.URL, "test"
	ms := httptest.NewServer(newServer(t, opts).Handler())
	t.Cleanup(ms.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   ms.URL,
		HTTPClient: &http.Client{Transport: headerTransport{base: http.DefaultTransport, h: hdr}},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func text(t *testing.T, r *mcp.CallToolResult, i int) string {
	t.Helper()
	if len(r.Content) <= i {
		t.Fatalf("result has %d content blocks", len(r.Content))
	}
	tc, ok := r.Content[i].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content %d is %T", i, r.Content[i])
	}
	return tc.Text
}

const testKey = "test-key"

func bearer(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

func TestListAndCall(t *testing.T) {
	api := &fakeAPI{}
	cs := connect(t, api, bearer(testKey), Options{})
	ctx := context.Background()

	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != len(ops(t)) {
		t.Fatalf("tools/list: %v %+v", err, list)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin", "accept_language": "fa-IR"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(text(t, res, 0)), &body); err != nil || body["status"] != "success" {
		t.Fatalf("body %q is not the API's JSON: %v", text(t, res, 0), err)
	}
	if m := text(t, res, 1); m != "Credits charged: 1. Credits remaining: 9999. Requests left this minute: 59 of 60. Request id: req-1." {
		t.Fatalf("credits line = %q", m)
	}
	r := api.last(t)
	if r.Method != http.MethodGet || r.URL.Path != "/v1/assets/bitcoin" {
		t.Fatalf("the API got %s %s", r.Method, r.URL)
	}
	for h, want := range map[string]string{"X-API-Key": testKey, "Authorization": "", "Accept-Language": "fa-IR", "User-Agent": "arzdigital-mcp/test", "X-Forwarded-For": ""} {
		if got := r.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}

	// Query parameters, typed as JSON numbers and booleans, become strings.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "listAssets", Arguments: map[string]any{"n": 50, "limit": 10, "verified": true}})
	if err != nil || res.IsError {
		t.Fatalf("listAssets: %v %+v", err, res)
	}
	if got := api.last(t).URL.RequestURI(); got != "/v1/assets?limit=10&n=50&verified=true" {
		t.Fatalf("the API got %s", got)
	}
}

func TestHooks(t *testing.T) {
	api := &fakeAPI{}
	var (
		mu       sync.Mutex
		calls    []string
		requests = map[string]int{}
	)
	cs := connect(t, api, http.Header{"Authorization": {"Bearer " + testKey}, "X-From": {"client"}}, Options{
		UserAgent: "custom/1",
		Prepare:   func(out *http.Request, in http.Header) { out.Header.Set("X-Seen", in.Get("X-From")) },
		OnToolCall: func(tool, status string, took time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			if took <= 0 {
				t.Errorf("%s took %s", tool, took)
			}
			calls = append(calls, tool+" "+status)
		},
		OnRequest: func(method string, status int) {
			mu.Lock()
			defer mu.Unlock()
			if method == http.MethodPost && status < 300 {
				requests[method]++
			}
		},
	})
	for _, args := range []map[string]any{{"slug": "bitcoin"}, {"slug": ".."}} {
		if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "getAsset", Arguments: args}); err != nil {
			t.Fatal(err)
		}
	}
	if r := api.last(t); r.Header.Get("X-Seen") != "client" || r.Header.Get("User-Agent") != "custom/1" {
		t.Fatalf("the API got %v", r.Header)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"getAsset 200", "getAsset invalid"}; !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if requests[http.MethodPost] < 2 {
		t.Fatalf("requests = %v", requests)
	}
}

// Over stdio there are no headers, so the key is the process's own.
func TestOwnKeyWithoutHTTP(t *testing.T) {
	for _, tt := range []struct {
		name, key string
		api       *fakeAPI
		want      string
		calls     int
	}{
		{"key", testKey, &fakeAPI{}, `"bitcoin"`, 1},
		{"no key", "", &fakeAPI{}, "No API key", 0},
		{"refused key", testKey, &fakeAPI{code: 401, body: `{}`}, "The key this server was started with was refused", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			as := httptest.NewServer(tt.api)
			defer as.Close()
			s := newServer(t, Options{BaseURL: as.URL, APIKey: tt.key})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st, ct := mcp.NewInMemoryTransports()
			done := make(chan error, 1)
			go func() { done <- s.Run(ctx, st) }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text(t, res, 0), tt.want) || tt.api.count() != tt.calls {
				t.Fatalf("%d calls, result %q", tt.api.count(), text(t, res, 0))
			}
			if tt.calls > 0 && tt.api.last(t).Header.Get("X-API-Key") != tt.key {
				t.Fatal("the key did not reach the API")
			}
			_ = cs.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return after the client left")
			}
		})
	}
}

// Over HTTP the process's own key is never lent to a caller without one.
func TestNoKeyOverHTTPIs401(t *testing.T) {
	s := newServer(t, Options{APIKey: "the owner's"})
	for _, auth := range []string{"", "Basic abc", "Bearer ", "Bearer"} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("Authorization %q: status %d", auth, w.Code)
		}
	}
}

func TestAPIErrorsAreToolErrors(t *testing.T) {
	api := &fakeAPI{code: 429, body: `{"status":{"error_code":1006,"error_message":"Rate limit exceeded"}}`}
	cs := connect(t, api, bearer(testKey), Options{})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "listAssets", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(text(t, res, 0), "HTTP 429") || !strings.Contains(text(t, res, 0), "1006") {
		t.Fatalf("result = %+v", res)
	}
	if m := text(t, res, 1); !strings.Contains(m, "Credits charged: 0") || !strings.Contains(m, "Retry after: 7 s") {
		t.Fatalf("credits line = %q", m)
	}
}

// A redirect is reported, not followed: following it would send the key to
// wherever it points.
func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := &fakeAPI{}
	es := httptest.NewServer(elsewhere)
	defer es.Close()
	cs := connect(t, http.RedirectHandler(es.URL, http.StatusFound), bearer(testKey), Options{})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}})
	if err != nil || !res.IsError || !strings.Contains(text(t, res, 0), "HTTP 302") {
		t.Fatalf("%v %+v", err, res)
	}
	if elsewhere.count() != 0 {
		t.Fatal("the redirect was followed")
	}
}

// Over HTTP a call uses the caller's key even when the process has its own.
func TestCallersKeyWins(t *testing.T) {
	api := &fakeAPI{}
	cs := connect(t, api, bearer("theirs"), Options{APIKey: "the owner's"})
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}}); err != nil {
		t.Fatal(err)
	}
	if got := api.last(t).Header.Get("X-API-Key"); got != "theirs" {
		t.Fatalf("the API got the key %q", got)
	}
}

func TestUnreachableAndOversized(t *testing.T) {
	var status string
	onCall := func(_, s string, _ time.Duration) { status = s }
	args := &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}}

	slow := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	res, err := connect(t, slow, bearer(testKey), Options{Timeout: 50 * time.Millisecond, OnToolCall: onCall}).CallTool(context.Background(), args)
	if err != nil || !res.IsError || !strings.Contains(text(t, res, 0), "timed out") || status != "unreachable" {
		t.Fatalf("slow API: %v %+v %s", err, res, status)
	}
	res, err = connect(t, &fakeAPI{}, bearer(testKey), Options{MaxResponseBytes: 10, OnToolCall: onCall}).CallTool(context.Background(), args)
	if err != nil || !res.IsError || !strings.Contains(text(t, res, 0), "larger than 10 bytes") || status != "200" {
		t.Fatalf("large answer: %v %+v %s", err, res, status)
	}
}

func TestBadArgumentsNeverReachTheAPI(t *testing.T) {
	api := &fakeAPI{}
	cs := connect(t, api, bearer(testKey), Options{})
	ctx := context.Background()
	for name, args := range map[string]map[string]any{
		"unknown argument": {"slug": "bitcoin", "fields": "price"},
		"dot dot":          {"slug": ".."},
		"missing slug":     {},
		"object value":     {"slug": map[string]any{"a": 1}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.IsError {
			t.Fatalf("%s: not an error", name)
		}
	}
	if api.count() != 0 {
		t.Fatalf("the API was called %d times", api.count())
	}
	// A slug is escaped, so it cannot change the path.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "a/../../key/info"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if p := api.last(t).URL.EscapedPath(); p != "/v1/assets/a%2F..%2F..%2Fkey%2Finfo" {
		t.Fatalf("path = %s", p)
	}
}

func TestBaseURLMustBeHTTP(t *testing.T) {
	for _, base := range []string{"api:8080", "ftp://api", "https://"} {
		if _, err := New(ops(t), Options{BaseURL: base}); err == nil {
			t.Fatalf("base URL %q accepted", base)
		}
	}
}

func TestBatchesAreRefused(t *testing.T) {
	s := newServer(t, Options{})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(` [{"jsonrpc":"2.0","id":1,"method":"tools/list"}]`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "batches") {
		t.Fatalf("batch: %d %s", w.Code, w.Body)
	}
}

func TestAPIKeyHeaderAndControlCharacters(t *testing.T) {
	api := &fakeAPI{}
	// A non-Bearer Authorization does not hide a valid X-API-Key.
	cs := connect(t, api, http.Header{"Authorization": {"Basic abc"}, "X-Api-Key": {testKey}}, Options{})
	ctx := context.Background()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if api.last(t).Header.Get("X-API-Key") != testKey {
		t.Fatal("X-API-Key did not reach the API")
	}
	n := api.count()
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin", "accept_language": "fa\x01IR"}})
	if err != nil || !res.IsError || !strings.Contains(text(t, res, 0), "Nothing was sent") {
		t.Fatalf("control character: %v %+v", err, res)
	}
	if api.count() != n {
		t.Fatal("the API was called")
	}
}

func TestListArgument(t *testing.T) {
	api := &fakeAPI{}
	cs := connect(t, api, bearer(testKey), Options{})
	ctx := context.Background()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getPrices", Arguments: map[string]any{"slugs": []any{"bitcoin", "ethereum"}}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if r := api.last(t); r.URL.Path != "/v1/prices" || r.URL.Query().Get("slugs") != "bitcoin,ethereum" {
		t.Fatalf("the API got %s", r.URL)
	}
	// A string that already holds commas is passed on for the API to check.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "getPrices", Arguments: map[string]any{"slugs": "tether,bitcoin"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if got := api.last(t).URL.Query().Get("slugs"); got != "tether,bitcoin" {
		t.Fatalf("slugs = %q", got)
	}
	calls := api.count()
	for name, v := range map[string]any{"number in the list": []any{"bitcoin", 1}, "comma inside a value": []any{"a,b"}, "object": map[string]any{"a": 1}} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "getPrices", Arguments: map[string]any{"slugs": v}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.IsError {
			t.Fatalf("%s: not an error", name)
		}
	}
	if api.count() != calls {
		t.Fatal("a bad list reached the API")
	}
}
