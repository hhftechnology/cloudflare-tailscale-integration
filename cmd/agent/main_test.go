package main

import (
	"strings"
	"testing"
)

func TestMainReportsInvalidStartupConfiguration(t *testing.T) {
	original := fatal
	t.Cleanup(func() { fatal = original })
	t.Setenv("CTI_WORKER_IMAGE", "")
	t.Setenv("CTI_WORKER_NETWORK", "")
	calls := 0
	fatal = func(args ...any) {
		calls++
		if len(args) != 1 {
			t.Fatalf("reported %d arguments; want the startup error alone", len(args))
		}
		err, ok := args[0].(error)
		if !ok || !strings.Contains(err.Error(), "set CTI_WORKER_IMAGE to an immutable local image ID") {
			t.Fatalf("expected the startup configuration error, got %v", args)
		}
	}
	main()
	if calls != 1 {
		t.Fatalf("logged %d startup errors; want 1", calls)
	}
}

func TestMainDoesNotReportSuccessfulExit(t *testing.T) {
	originalServe, originalFatal := serve, fatal
	t.Cleanup(func() { serve, fatal = originalServe, originalFatal })
	called := false
	serve = func() error {
		called = true
		return nil
	}
	fatal = func(args ...any) { t.Fatalf("reported unexpected fatal error: %v", args) }
	main()
	if !called {
		t.Fatal("startup did not run")
	}
}
