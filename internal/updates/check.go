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
	if resp.StatusCode != 200 {
		return errors.New("release metadata unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}
func (c *Checker) read(ctx context.Context) (Versions, Versions, bool) {
	var remote, up Versions
	for _, p := range []struct {
		repo, prefix string
		dest         *string
	}{{repo, "v", &up.Manager}, {"cloudflare/cloudflared", "", &up.Cloudflared}, {"tailscale/tailscale", "v", &up.Tailscale}} {
		var item struct {
			Tag               string `json:"tag_name"`
			Draft, Prerelease bool
		}
		if c.get(ctx, "https://api.github.com/repos/"+p.repo+"/releases/latest", &item) != nil || item.Draft || item.Prerelease || !strings.HasPrefix(item.Tag, p.prefix) {
			return remote, up, false
		}
		*p.dest = strings.TrimPrefix(item.Tag, p.prefix)
		if !version.MatchString(*p.dest) {
			return remote, up, false
		}
	}
	if c.get(ctx, "https://github.com/"+repo+"/releases/download/v"+up.Manager+"/release.json", &remote) != nil || remote.Manager != up.Manager || !version.MatchString(remote.Cloudflared) || !version.MatchString(remote.Tailscale) || !sha.MatchString(remote.Revision) {
		return remote, up, false
	}
	for _, part := range []string{"manager", "agent", "worker"} {
		if !digest.MatchString(remote.Digests[part]) {
			return remote, up, false
		}
	}
	return remote, up, true
}
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.status
	if s.LastSuccess == nil || time.Since(*s.LastSuccess) > interval+time.Hour {
		s.Verified = false
	}
	return s
}
func (c *Checker) Check(ctx context.Context, manual bool) {
	c.mu.Lock()
	gap := interval
	if manual {
		gap = time.Minute
	}
	if c.checking || c.status.Disabled || time.Since(c.attempted) < gap {
		c.mu.Unlock()
		return
	}
	c.checking = true
	c.attempted = time.Now()
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	remote, up, ok := c.read(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checking = false
	c.status.Verified = ok
	if ok {
		now := time.Now().UTC()
		c.status.LastSuccess = &now
		c.status.Latest = &remote
		c.status.Upstream = &up
	}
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
