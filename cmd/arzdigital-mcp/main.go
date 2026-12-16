// Command arzdigital-mcp is an MCP server for the ArzDigital Data API.
//
//	ARZDIGITAL_API_KEY=... arzdigital-mcp      one local client, over stdio
//	arzdigital-mcp -http 127.0.0.1:8083        Streamable HTTP at /mcp
//
// Over HTTP every caller sends their own key as "Authorization: Bearer <key>",
// and ARZDIGITAL_API_KEY is not used.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ArzDigitalLabs/arzdigital-api/mcpserver"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Getenv, &mcp.StdioTransport{}, os.Stdout, os.Stderr)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "arzdigital-mcp:", err)
		os.Exit(1)
	}
}

// run is main with its surroundings passed in. Over stdio, stdout belongs to
// the protocol, so everything else is written to stderr.
func run(ctx context.Context, args []string, env func(string) string, stdio mcp.Transport, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("arzdigital-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("http", "", "serve Streamable HTTP at /mcp on this address, such as 127.0.0.1:8083, instead of stdio")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *showVersion {
		_, err := fmt.Fprintln(stdout, version())
		return err
	}

	ops, err := mcpserver.DefaultOperations()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	opts := mcpserver.Options{BaseURL: env("ARZDIGITAL_BASE_URL"), Version: version(), Log: log}
	if *addr == "" {
		if opts.APIKey = env("ARZDIGITAL_API_KEY"); opts.APIKey == "" {
			return errors.New("ARZDIGITAL_API_KEY is not set. Make a key in https://console.arzdigital.com/keys")
		}
	}
	s, err := mcpserver.New(ops, opts)
	if err != nil {
		return err
	}
	if *addr == "" {
		if err := s.Run(ctx, stdio); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	log.Info("listening", "url", "http://"+l.Addr().String()+"/mcp")
	return serve(ctx, l, s.Handler())
}

func serve(ctx context.Context, l net.Listener, h http.Handler) error {
	mux := http.NewServeMux()
	mux.Handle("/mcp", h)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done <- srv.Shutdown(sctx)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}

// version is the module version the binary was installed at.
func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
