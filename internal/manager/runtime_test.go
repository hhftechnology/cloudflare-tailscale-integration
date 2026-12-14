package manager

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestProxy(t *testing.T) {
	in, client := net.Pipe()
	out, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { bridge(ctx, in, out); close(done) }()
	go io.Copy(server, server)
	client.SetDeadline(time.Now().Add(2 * time.Second))
	client.Write([]byte("hello"))
	b := make([]byte, 5)
	if _, err := io.ReadFull(client, b); err != nil || string(b) != "hello" {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("leaked connection")
	}
}
func TestRuntimeLifecycle(t *testing.T) {
	r := NewRuntime(t.TempDir())
	defer r.Close()
	c := sample()
	x := c.Connectors[0]
	x.Enabled = false
	if err := r.Set(context.Background(), x, c, false); err != nil {
		t.Fatal(err)
	}
	if r.Status("a") != "stopped" {
		t.Fatal(r.Status("a"))
	}
	x.Kind = "cloudflare"
	x.Enabled = true
	x.Token = "private-key"
	x.Mode = "external"
	t.Setenv("PATH", t.TempDir())
	if err := r.Set(context.Background(), x, c, false); err == nil {
		t.Fatal("missing cloudflared")
	}
}
