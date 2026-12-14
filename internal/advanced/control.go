// Package advanced defines the only operations accepted by the private worker agent.
package advanced

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Route struct {
	Port   uint16
	Target string
}

type Settings struct {
	Hostname, AuthKey, AdvertiseRoutes     string
	SSH, ExitNode, AcceptRoutes, AcceptDNS bool
	Routes                                 []Route
}

type Request struct {
	ID        string
	Operation string
	Settings  *Settings
}

const (
	Run     = "run"
	Restart = "restart"
	Stop    = "stop"
	Remove  = "remove"
)

var (
	identifier  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	label       = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	unavailable = errors.New("restricted agent unavailable, check the agent and control socket")
)

func (s Settings) NeedsTUN() bool {
	return s.ExitNode || s.AcceptRoutes || s.AcceptDNS || s.AdvertiseRoutes != ""
}

func (q Request) valid() bool {
	if !identifier.MatchString(q.ID) {
		return false
	}
	switch q.Operation {
	case Stop, Remove:
		return q.Settings == nil
	case Run, Restart:
		return q.Settings != nil && q.Settings.Valid()
	default:
		return false
	}
}

func (s Settings) Valid() bool {
	if !label.MatchString(s.Hostname) || len(s.AuthKey) > 4096 || strings.ContainsAny(s.AuthKey, "\x00\r\n") || len(s.Routes) > 1024 {
		return false
	}
	if s.AdvertiseRoutes != "" {
		for _, v := range strings.Split(s.AdvertiseRoutes, ",") {
			p, err := netip.ParsePrefix(v)
			if err != nil || p.Bits() == 0 || p != p.Masked() {
				return false
			}
		}
	}
	seen := map[uint16]bool{0: true, 22: s.SSH}
	for _, r := range s.Routes {
		if seen[r.Port] || !validTarget(r.Target) {
			return false
		}
		seen[r.Port] = true
	}
	return true
}

func validTarget(target string) bool {
	h, p, err := net.SplitHostPort(target)
	n, e := strconv.ParseUint(p, 10, 16)
	if err != nil || e != nil || n == 0 || len(h) > 253 {
		return false
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return AllowedIP(ip)
	}
	switch strings.ToLower(h) {
	case "localhost", "agent", "manager", "gateway", "host.docker.internal", "gateway.docker.internal", "metadata.google.internal":
		return false
	}
	for _, part := range strings.Split(h, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func AllowedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) && !netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
}

func unixClient(path string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}},
		Timeout:       65 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ErrInvalidSettings means the worker agent rejected the Set request as invalid.
var ErrInvalidSettings = errors.New("invalid advanced worker settings")

type Client struct {
	client  *http.Client
	keyPath string
}

func NewClient(socket string) *Client {
	return &Client{unixClient(socket), filepath.Join(filepath.Dir(socket), "agent.key")}
}

func (c *Client) Set(ctx context.Context, q Request) error {
	key, err := os.ReadFile(c.keyPath)
	if err != nil || len(key) < 32 {
		return unavailable
	}
	data, err := json.Marshal(q)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://agent/v1/set", bytes.NewReader(data))
	if err != nil {
		return unavailable
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	res, err := c.client.Do(req)
	if err != nil {
		return unavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 204:
		return nil
	case 400:
		return ErrInvalidSettings
	case 409:
		return errOwnership
	case 503:
		return errors.New("worker unavailable, verify TUN support, enrollment and worker configuration")
	default:
		return unavailable
	}
}

func handler(key string, set func(context.Context, Request) error, health func(context.Context, string) (Health, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(key) < 32 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			w.WriteHeader(403)
			return
		}
		if strings.HasPrefix(r.URL.Path, healthPrefix) && health != nil {
			serveHealth(w, r, health)
			return
		}
		var q Request
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10))
		d.DisallowUnknownFields()
		if r.Method != "POST" || r.RequestURI != "/v1/set" || d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF || !q.valid() {
			w.WriteHeader(400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		err := set(ctx, q)
		switch {
		case errors.Is(err, errOwnership):
			w.WriteHeader(409)
		case err != nil:
			w.WriteHeader(503)
		default:
			w.WriteHeader(204)
		}
	})
}
