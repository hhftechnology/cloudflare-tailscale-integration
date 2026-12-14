// Command manager serves the embedded dashboard and its API.
package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/manager"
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
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	syscall.Umask(0077)
	if len(os.Args) == 2 && os.Args[1] == "health" {
		c := http.Client{Timeout: 3 * time.Second}
		r, err := c.Get("http://127.0.0.1:8080/healthz")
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
	if len(os.Args) > 1 {
		if len(os.Args) != 3 || os.Args[1] != "recover" {
			return errors.New("usage: manager [health | recover USERNAME < password-file]")
		}
		line, _, err := bufio.NewReader(os.Stdin).ReadLine()
		if err != nil {
			return err
		}
		return s.Auth.Recover(os.Args[2], string(line))
	}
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
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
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
			if err := s.Runtime.ServeManagement(ctx, remote, mgmt); err != nil && ctx.Err() == nil {
				log.Print("Management identity unavailable. Use host loopback for recovery.")
			}
		}()
	}
	srv := &http.Server{Addr: ":8080", Handler: handler, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 65 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		srv.Shutdown(shutdown)
	}()
	fmt.Println("Service manager listening on :8080")
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
