package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupRequiresStrongToken(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN_FILE", "")
	for _, v := range []string{"", "short"} {
		t.Setenv("CTI_SETUP_TOKEN", v)
		s, err := Open(t.TempDir(), make([]byte, 32))
		if err == nil {
			s.Close()
			t.Fatal("no setup token accepted")
		}
		if !strings.Contains(err.Error(), "CTI_SETUP_TOKEN") {
			t.Fatal(err)
		}
	}
}
func TestEnrollmentPreflight(t *testing.T) {
	r := NewRuntime(t.TempDir())
	c := sample()
	if r.enrollment(empty(), c) == nil {
		t.Fatal("new identity without key")
	}
	dir := filepath.Join(r.dir, "nodes", "b")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tailscaled.state"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.enrollment(empty(), c); err != nil {
		t.Fatal(err)
	}
}

type delayedWorker struct{ entered, done chan struct{} }

func (w delayedWorker) Set(ctx context.Context, x Connector, _ Config, _ bool) error {
	if x.ID == "slow" {
		close(w.entered)
		select {
		case <-w.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (delayedWorker) Status(string) string { return "active" }
func TestConcurrentRuntimeAndLogLimit(t *testing.T) {
	r := NewRuntime(t.TempDir())
	w := delayedWorker{make(chan struct{}), make(chan struct{})}
	r.worker = w
	defer r.Close()
	defer close(w.done)
	go r.Set(t.Context(), Connector{Kind: "advanced", ID: "slow"}, empty(), false)
	<-w.entered
	done := make(chan error, 1)
	go func() { done <- r.Set(t.Context(), Connector{Kind: "advanced", ID: "fast"}, empty(), false) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("independent operation blocked")
	}
	failed := r.destinationFailure("fast", "route", 443)
	for range 500 {
		failed()
	}
	if len(r.Logs("fast")) != 2 {
		t.Fatal("failure flood evicted lifecycle event")
	}
	for i := range 200 {
		r.record("fast", "test", "info", fmt.Sprint(i), "")
	}
	if len(r.Logs("fast")) != 100 {
		t.Fatal("log limit")
	}
}
