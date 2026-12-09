package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/gateway"
	"opencrabs2api/internal/telemetry"
	"opencrabs2api/internal/upstream"
)

// fileSink adapts a telemetry.LogFile to an io.Writer that never fails the
// logger: log write errors are latched in the sink, not propagated.
type fileSink struct{ sink *telemetry.LogFile }

func (s fileSink) Write(p []byte) (int, error) {
	n, _ := s.sink.Write(p)
	if n < len(p) {
		return len(p), nil
	}
	return n, nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("startup failed", "error", err)
		os.Exit(1)
	}
}
func run() error {
	path := flag.String("config", "config.json", "configuration path (created on first run)")
	listen := flag.String("listen", "", "override listen address")
	showKey := flag.Bool("print-key", false, "print the first local API key and exit")
	version := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *version {
		fmt.Println("opencrabs2api 0.3.0")
		return nil
	}
	absolute, err := filepath.Abs(*path)
	if err != nil {
		return err
	}
	cfg, err := config.Load(absolute)
	if err != nil {
		return err
	}
	// Optional rotating log file (opencode2api v1.5.2, #116): when configured,
	// slog output goes only to that file; script-level stderr redirection then
	// receives only pre-config errors. Fail-open: a bad log path keeps stderr.
	if cfg.Logging.FilePath != "" {
		sink := telemetry.NewLogFile()
		if err := sink.Apply(cfg.Logging.FilePath); err != nil {
			slog.Warn("log file disabled, continuing on stderr", "path", cfg.Logging.FilePath, "error", err)
		} else {
			slog.SetDefault(slog.New(slog.NewTextHandler(fileSink{sink}, nil)))
			defer sink.Close()
		}
	}
	if *showKey {
		fmt.Println(cfg.ServerKeys[0])
		return nil
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	up := upstream.New(cfg)
	defer up.HTTP.CloseIdleConnections()
	// Provision only when the operator has enabled it; credentials from the
	// installed application are read on each request, so updates take effect.
	if _, err = up.Token(ctx); err != nil {
		return err
	}
	g := gateway.New(cfg, up)
	server := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20, BaseContext: func(net.Listener) context.Context { return ctx }}
	go g.PollModels(ctx)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("opencrabs2api started", "address", listener.Addr().String(), "config", absolute, "connection", "direct", "credential_source", up.Source())
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		return nil
	}
}
