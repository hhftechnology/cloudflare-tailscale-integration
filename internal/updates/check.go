// Package updates reads public release metadata. It never controls Docker.
package updates

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed components.json
var pins []byte
var Version = "dev"
var Revision string

const repo = "hhftechnology/cloudflare-tailscale-integration"
const interval = 12 * time.Hour
const manualInterval = 15 * time.Minute

var errMetadata = errors.New("invalid release metadata")

type rateLimit struct{ retry time.Time }

func (rateLimit) Error() string { return "GitHub rate limit" }

var version = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})\.(0|[1-9][0-9]{0,6})\.(0|[1-9][0-9]{0,6})$`)
var digest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

type Versions struct {
	Manager     string            `json:"manager"`
	Cloudflared string            `json:"cloudflared"`
	Tailscale   string            `json:"tailscale"`
	Revision    string            `json:"revision,omitempty"`
	Fixes       []string          `json:"fixes,omitempty"`
	Digests     map[string]string `json:"digests,omitempty"`
}
type Status struct {
	Installed   Versions   `json:"installed"`
	Latest      *Versions  `json:"latest,omitempty"`
	Upstream    *Versions  `json:"upstream,omitempty"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	Verified    bool       `json:"verified"`
	Checking    bool       `json:"checking,omitempty"`
	Failure     string     `json:"failure,omitempty"`
	RetryAt     *time.Time `json:"retryAt,omitempty"`
	Disabled    bool       `json:"disabled"`
	Advanced    bool       `json:"advanced"`
	Tag         string     `json:"tag"`
	Registry    string     `json:"registry"`
	Project     string     `json:"project,omitempty"`
}
type Checker struct {
	mu        sync.Mutex
	checking  bool
	attempted time.Time
	limited   time.Time
	retryAt   time.Time
	status    Status
	get       func(context.Context, string, any) error
}

func New() *Checker {
	s := Status{Advanced: os.Getenv("CTI_AGENT_SOCKET") != "", Tag: os.Getenv("CTI_IMAGE_TAG"), Registry: os.Getenv("CTI_IMAGE_REPOSITORY"), Disabled: os.Getenv("CTI_UPDATE_CHECKS") == "off"}
	s.Project = os.Getenv("CTI_COMPOSE_PROJECT")
	if err := json.Unmarshal(pins, &s.Installed); err != nil {
		panic(err)
	}
	s.Installed.Manager = strings.TrimPrefix(Version, "v")
	s.Installed.Revision = Revision
	return &Checker{status: s, get: fetch}
}
func fetch(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || req.URL.Scheme != "https" || req.URL.Hostname() != "release-assets.githubusercontent.com" {
			return errors.New("unexpected release redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if retry, limited := rateLimitUntil(resp, time.Now()); limited {
			return rateLimit{retry}
		}
		return errors.New("release metadata unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
func rateLimitUntil(resp *http.Response, now time.Time) (time.Time, bool) {
	if resp.StatusCode != http.StatusTooManyRequests &&
		!(resp.StatusCode == http.StatusForbidden &&
			(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")) {
		return time.Time{}, false
	}
	until := now.Add(manualInterval)
	if seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 32); err == nil && seconds > 0 {
		until = maxTime(until, now.Add(time.Duration(seconds)*time.Second))
	} else if date, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
		until = maxTime(until, date)
	}
	if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		until = maxTime(until, time.Unix(reset, 0))
	}
	// Never let an invalid far-future header make status JSON unrepresentable.
	return minTime(until, now.Add(7*24*time.Hour)).UTC(), true
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (c *Checker) read(ctx context.Context) (Versions, Versions, error) {
	var remote, up Versions
	for _, p := range []struct {
		repo, prefix string
		dest         *string
	}{{repo, "v", &up.Manager}, {"cloudflare/cloudflared", "", &up.Cloudflared}, {"tailscale/tailscale", "v", &up.Tailscale}} {
		var item struct {
			Tag               string `json:"tag_name"`
			Draft, Prerelease bool
		}
		if err := c.get(ctx, "https://api.github.com/repos/"+p.repo+"/releases/latest", &item); err != nil {
			return remote, up, err
		}
		if item.Draft || item.Prerelease || !strings.HasPrefix(item.Tag, p.prefix) {
			return remote, up, errMetadata
		}
		*p.dest = strings.TrimPrefix(item.Tag, p.prefix)
		if !version.MatchString(*p.dest) {
			return remote, up, errMetadata
		}
	}
	if err := c.get(ctx, "https://github.com/"+repo+"/releases/download/v"+up.Manager+"/release.json", &remote); err != nil {
		return remote, up, err
	}
	if remote.Manager != up.Manager || !version.MatchString(remote.Cloudflared) || !version.MatchString(remote.Tailscale) || !sha.MatchString(remote.Revision) {
		return remote, up, errMetadata
	}
	for _, part := range []string{"manager", "agent", "worker"} {
		if !digest.MatchString(remote.Digests[part]) {
			return remote, up, errMetadata
		}
	}
	return remote, up, nil
}
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	s.Checking = c.checking
	now := time.Now()
	if now.Before(c.retryAt) {
		retry := c.retryAt
		s.RetryAt = &retry
	}
	// Verified includes freshness. Consumers need not use their local clocks.
	if s.LastSuccess == nil || !now.Before(s.LastSuccess.Add(interval+time.Hour)) {
		s.Verified = false
	}
	return s
}
func (c *Checker) begin(ctx context.Context, manual bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	gap := interval
	if manual {
		gap = manualInterval
	}
	now := time.Now()
	if ctx.Err() != nil || c.checking || c.status.Disabled || now.Before(c.limited) || now.Sub(c.attempted) < gap {
		return false
	}
	c.checking = true
	c.attempted = now
	c.retryAt = now.Add(manualInterval).UTC()
	return true
}

// Start accepts a check without holding the HTTP request open. Pass an
// application-lifetime context so navigating away does not cancel the check.
func (c *Checker) Start(ctx context.Context) {
	if c.begin(ctx, true) {
		go c.check(ctx)
	}
}

func (c *Checker) Check(ctx context.Context, manual bool) {
	if c.begin(ctx, manual) {
		c.check(ctx)
	}
}

func (c *Checker) check(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	remote, up, err := c.read(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checking = false
	if err != nil {
		var limited rateLimit
		switch {
		case errors.As(err, &limited):
			c.limited = limited.retry
			c.retryAt = maxTime(c.retryAt, limited.retry).UTC()
			c.status.Failure = "rate_limited"
		case errors.Is(err, errMetadata):
			c.status.Failure = "invalid_metadata"
		default:
			c.status.Failure = "unavailable"
		}
		return // Keep the last verified metadata until its freshness window expires.
	}
	now := time.Now().UTC()
	c.limited = time.Time{}
	c.status.Failure = ""
	c.status.Verified = true
	c.status.LastSuccess = &now
	c.status.Latest = &remote
	c.status.Upstream = &up
}
func (c *Checker) Run(ctx context.Context) {
	for {
		c.Check(ctx, false)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
