// Command manager serves the embedded dashboard and its API.
package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/manager"
	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/updates"
)

//go:embed all:public
var static embed.FS

func secret(name string) (string, error) {
	if path := os.Getenv(name + "_FILE"); path != "" {
		if os.Getenv(name) != "" {
			return "", errors.New("set only one source for " + name)
		}
		v, err := os.ReadFile(path)
		return strings.TrimSpace(string(v)), err
	}
	return os.Getenv(name), nil
}
func main() {
	syscall.Umask(0077)
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(context.Background(), os.Args[1:], os.Stdin, commandIO{
		shutdown:        shutdownContext,
		health:          (&http.Client{Timeout: 3 * time.Second}).Get,
		listen:          (*http.Server).ListenAndServe,
		serveManagement: (*manager.Runtime).ServeManagement,
	}); err != nil {
		slog.Error("Manager startup failed", "reason", startupFailure(err))
		os.Exit(1)
	}
}

func shutdownContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// commandIO isolates network I/O without substituting the manager, database or HTTP handlers.
type commandIO struct {
	shutdown        func(context.Context) (context.Context, context.CancelFunc)
	health          func(string) (*http.Response, error)
	listen          func(*http.Server) error
	serveManagement func(*manager.Runtime, context.Context, http.Handler, string) error
}

func run(parent context.Context, args []string, input io.Reader, io commandIO) error {
	if len(args) == 1 && args[0] == "health" {
		r, err := io.health("http://127.0.0.1:8080/healthz")
		if err != nil {
			return err
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			return errors.New("unhealthy")
		}
		return nil
	}
	dir := os.Getenv("CTI_DATA_DIR")
	if dir == "" {
		dir = "/data"
	}
	raw, err := secret("CTI_MASTER_KEY")
	if err != nil {
		return err
	}
	if raw == "" && manager.LegacyConfigured() {
		return errors.New("migration required: the legacy container cannot upgrade in place. Keep the old state, start a separate manager with its own secrets and import settings. See https://github.com/hhftechnology/cloudflare-tailscale-integration/blob/main/MIGRATION.md")
	}
	key, err := hex.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return errors.New("CTI_MASTER_KEY_FILE must contain a 32-byte hex key")
	}
	s, err := manager.Open(dir, key)
	if err != nil {
		return err
	}
	defer s.Close()
	if len(args) > 0 {
		if len(args) != 2 || args[0] != "recover" {
			return errors.New("usage: manager [health | recover USERNAME < password-file]")
		}
		line, _, err := bufio.NewReader(input).ReadLine()
		if err != nil {
			return err
		}
		return s.Auth.Recover(args[1], string(line))
	}
	slog.Info("Manager data opened", "event", "manager_data_ready", "version", updates.Version, "revision", updates.Revision, "custom_data_directory", dir != "/data")
	if err := s.Restore(); err != nil {
		return err
	}
	ui, err := fs.Sub(static, "public")
	if err != nil {
		return err
	}
	files := http.FileServerFS(ui)
	s.Handler.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/assets/") && r.URL.Path != "/favicon.svg" {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		files.ServeHTTP(w, r)
	})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		s.Handler.ServeHTTP(w, r)
	})
	shutdown := io.shutdown
	if shutdown == nil {
		shutdown = context.WithCancel
	}
	ctx, cancel := shutdown(parent)
	defer cancel()
	go s.Updates.Run(ctx)
	mgmt, err := secret("CTI_MANAGEMENT_AUTH_KEY")
	if err != nil {
		return err
	}
	if mgmt != "" {
		go func() {
			remote := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/setup" {
					http.NotFound(w, r)
					return
				}
				handler.ServeHTTP(w, r)
			})
			if err := io.serveManagement(s.Runtime, ctx, remote, mgmt); err != nil && ctx.Err() == nil {
				slog.Warn("Management identity unavailable. Use host loopback for recovery.", "event", "management_unavailable")
			}
		}()
	}
	srv := &http.Server{Addr: ":8080", Handler: handler, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 65 * time.Second}
	shutdownComplete := make(chan struct{})
	go func() {
		defer close(shutdownComplete)
		<-ctx.Done()
		slog.Info("Manager shutting down", "event", "manager_shutdown")
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		srv.Shutdown(shutdown)
	}()
	slog.Info("Service manager starting", "event", "manager_starting", "port", 8080)
	err = io.listen(srv)
	cancel()
	<-shutdownComplete
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	slog.Info("Service manager stopped", "event", "manager_stopped")
	return nil
}

func startupFailure(err error) string {
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "migration required:"):
		return "Legacy settings require a separate manager and import. See MIGRATION.md."
	case msg == "CTI_MASTER_KEY_FILE must contain a 32-byte hex key":
		return msg
	case msg == "unhealthy":
		return msg
	case msg == "usage: manager [health | recover USERNAME < password-file]":
		return msg
	default:
		return "Check configuration, permissions, and port availability."
	}
}
