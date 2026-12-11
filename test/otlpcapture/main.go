// Command otlpcapture is the local Claude Code usage tracker. It receives
// OpenTelemetry data from Claude Code, turns it into privacy-safe rows and
// stores them durably as daily JSON-lines files.
//
// Usage:
//
//	otlpcapture [-addr 127.0.0.1:4318] [-data-dir data] [-token-file path] [-capture-dir fixtures]
//
// The bearer token comes from $CLAUDETRACK_TOKEN or, if that is unset, from
// -token-file. It is never a flag value, so it does not show up in the
// process list.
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
	"strings"
	"syscall"
	"time"

	"claudetrack/otlpcapture/internal/fixture"
	"claudetrack/otlpcapture/internal/pipeline"
	"claudetrack/otlpcapture/internal/receiver"
	"claudetrack/otlpcapture/internal/store"
)

const (
	tokenEnv        = "CLAUDETRACK_TOKEN"
	shutdownTimeout = 10 * time.Second
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "otlpcapture:", err)
		os.Exit(1)
	}
}

type config struct {
	addr         string
	dataDir      string
	captureDir   string
	maxBodyBytes int64
	minFreeMB    uint64
	verbose      bool
	tokenFile    string
	token        string
}

func parseConfig(args []string, getenv func(string) string) (config, error) {
	var cfg config
	flags := flag.NewFlagSet("otlpcapture", flag.ContinueOnError)
	flags.StringVar(&cfg.addr, "addr", "127.0.0.1:4318", "listen address")
	flags.StringVar(&cfg.dataDir, "data-dir", "data", "directory for stored rows")
	flags.StringVar(&cfg.captureDir, "capture-dir", "", "if set, also keep every raw request here as a fixture")
	flags.Int64Var(&cfg.maxBodyBytes, "max-body-bytes", receiver.DefaultMaxBodyBytes, "largest accepted request body, in bytes")
	flags.Uint64Var(&cfg.minFreeMB, "min-free-mb", 512, "refuse writes when free disk space drops below this many MiB")
	flags.BoolVar(&cfg.verbose, "v", false, "log every flattened batch")
	flags.StringVar(&cfg.tokenFile, "token-file", "", "file holding the bearer token (mode 0600); used when $"+tokenEnv+" is unset")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	cfg.token = getenv(tokenEnv)
	if cfg.token == "" && cfg.tokenFile != "" {
		token, err := readTokenFile(cfg.tokenFile)
		if err != nil {
			return config{}, err
		}
		cfg.token = token
	}

	// Without a token, anyone who can reach the port could write data.
	// That is only acceptable when nothing but this machine can reach it.
	if cfg.token == "" && !isLoopback(cfg.addr) {
		return config{}, fmt.Errorf("a token ($%s or -token-file) is required when listening on %s (not loopback)", tokenEnv, cfg.addr)
	}
	return cfg, nil
}

// readTokenFile returns the token stored in path. It refuses a file that
// other users can read, since the token would then not be a secret.
func readTokenFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("token file %s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("token file %s has mode %04o; run: chmod 600 %q", path, perm, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}
	return token, nil
}

// isLoopback reports whether addr only accepts connections from this machine.
func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func run(ctx context.Context, args []string, getenv func(string) string) error {
	cfg, err := parseConfig(args, getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	level := slog.LevelInfo
	if cfg.verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if cfg.token == "" {
		logger.Warn("authentication disabled; acceptable only on loopback", "env", tokenEnv)
	}

	rowStore, err := store.Open(cfg.dataDir, cfg.minFreeMB<<20)
	if err != nil {
		return err
	}
	var capture *fixture.Store
	if cfg.captureDir != "" {
		if capture, err = fixture.NewStore(cfg.captureDir); err != nil {
			return err
		}
	}

	srv := &http.Server{
		Addr: cfg.addr,
		Handler: receiver.NewHandler(pipeline.NewTracker(rowStore, capture, logger), receiver.Config{
			Token:        cfg.token,
			MaxBodyBytes: cfg.maxBodyBytes,
			Logger:       logger,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	logger.Info("listening", "addr", cfg.addr, "data_dir", cfg.dataDir, "capture_dir", cfg.captureDir)

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	// Let in-flight requests finish storing before exiting, so nothing the
	// exporter was told is stored gets lost.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("stopped")
	return nil
}
