package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

func TestConfiguration(t *testing.T) {
	l := advanced.Launch{Settings: advanced.Settings{Hostname: "node", AuthKey: "synthetic", SSH: true, ExitNode: true, AcceptRoutes: true, AcceptDNS: true, AdvertiseRoutes: "10.10.0.0/16"}}
	a := args(l)
	for _, flag := range []string{"--ssh=true", "--advertise-exit-node=true", "--accept-dns=true", "--accept-routes=true", "--advertise-routes=10.10.0.0/16", "--auth-key=file:/run/authkey"} {
		if !slices.Contains(a, flag) {
			t.Fatal("missing", flag)
		}
	}
	if strings.Contains(strings.Join(a, " "), l.AuthKey) {
		t.Fatal("secret exposed")
	}
}

func TestDestination(t *testing.T) {
	for _, target := range []string{"127.0.0.1:22", "169.254.169.254:80", "100.88.12.1:80", "[::1]:22"} {
		if _, err := destination(t.Context(), target); err == nil {
			t.Fatal("accepted", target)
		}
	}
	if addr, err := destination(t.Context(), "192.0.2.1:8080"); err != nil || addr != "192.0.2.1:8080" {
		t.Fatal(addr, err)
	}
}
