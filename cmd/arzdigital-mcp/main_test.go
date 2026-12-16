package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ArzDigitalLabs/arzdigital-api/mcpserver"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// api stands in for the Data API and remembers the key it was sent.
func api(t *testing.T) (url string, key *atomic.Value) {
	t.Helper()
	key = &atomic.Value{}
	key.Store("")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key.Store(r.Header.Get("X-API-Key"))
		_, _ = w.Write([]byte(`{"status":"success","data":{"path":"` + r.URL.Path + `"}}`))
	}))
	t.Cleanup(s.Close)
	return s.URL, key
}

func getAsset(t *testing.T, tr mcp.Transport) string {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "getAsset", Arguments: map[string]any{"slug": "bitcoin"}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func TestStdio(t *testing.T) {
	url, key := api(t)
	st, ct := mcp.NewInMemoryTransports()
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), nil, env(map[string]string{"ARZDIGITAL_API_KEY": "mine", "ARZDIGITAL_BASE_URL": url}), st, &stdout, &stderr)
	}()
	if got := getAsset(t, ct); !strings.Contains(got, "/v1/assets/bitcoin") || key.Load() != "mine" {
		t.Fatalf("result %q with key %q", got, key.Load())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not exit after the client left")
	}
	if stdout.Len() > 0 {
		t.Fatalf("stdout belongs to the protocol, got %q", &stdout)
	}
}

func TestRefusesToStart(t *testing.T) {
	for name, tt := range map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no key":      {nil, nil, "ARZDIGITAL_API_KEY is not set"},
		"bad URL":     {nil, map[string]string{"ARZDIGITAL_API_KEY": "k", "ARZDIGITAL_BASE_URL": "api:80"}, "not an http(s) URL"},
		"an argument": {[]string{"serve"}, nil, `unexpected argument "serve"`},
		"bad address": {[]string{"-http", "nowhere"}, nil, "address"},
	} {
		err := run(context.Background(), tt.args, env(tt.env), nil, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tt.want)
		}
	}
}

func TestServe(t *testing.T) {
	url, key := api(t)
	ops, err := mcpserver.DefaultOperations()
	if err != nil {
		t.Fatal(err)
	}
	s, err := mcpserver.New(ops, mcpserver.Options{BaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, l, s.Handler()) }()

	endpoint := "http://" + l.Addr().String() + "/mcp"
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without a key: %d", resp.StatusCode)
	}
	got := getAsset(t, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: withKey("theirs")}, MaxRetries: -1})
	if !strings.Contains(got, "/v1/assets/bitcoin") || key.Load() != "theirs" {
		t.Fatalf("result %q with key %q", got, key.Load())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}

type withKey string

func (k withKey) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(k))
	return http.DefaultTransport.RoundTrip(r)
}
