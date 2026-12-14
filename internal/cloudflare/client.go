// Package cloudflare manages reviewed, remotely configured Cloudflare tunnels.
// A connector run token is never used by this package.
package cloudflare

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

type Client struct {
	base, account, tunnel, zone, token string
	ownerKey                           []byte
	http                               *http.Client
}

func New(accountID, tunnelID, zoneID, apiToken string) *Client {
	return &Client{
		base:    "https://api.cloudflare.com/client/v4",
		account: accountID, tunnel: tunnelID, zone: zoneID, token: apiToken,
		http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// WithOwnerKey scopes resource markers to this installation. Supply the same
// secret on every restart. Losing it makes existing DNS and apps read-only.
func (c *Client) WithOwnerKey(key []byte) *Client {
	copy := *c
	copy.ownerKey = bytes.Clone(key)
	return &copy
}

func (c *Client) marker(kind, host string) string {
	if len(c.ownerKey) < 16 {
		return ""
	}
	mac := hmac.New(sha256.New, c.ownerKey)
	fmt.Fprintf(mac, "cti/v1/%s/%s/%s/%s/%s", c.account, c.tunnel, c.zone, kind, host)
	return fmt.Sprintf("cti-%x", mac.Sum(nil)[:16])
}

func (c *Client) access() string { return "/accounts/" + c.account + "/access" }
func (c *Client) dns() string    { return "/zones/" + c.zone + "/dns_records" }
func (c *Client) config() string {
	return "/accounts/" + c.account + "/cfd_tunnel/" + c.tunnel + "/configurations"
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var errResponse = errors.New("invalid or incomplete Cloudflare response")

type pageInfo struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalPages int `json:"total_pages"`
	TotalCount int `json:"total_count"`
}

// Neither a provider error body nor a transport error (which may contain
// request details) belongs in a persisted operation or browser response.
func (c *Client) request(ctx context.Context, method, path string, data, result any) (pageInfo, error) {
	var response struct {
		Success bool
		Result  json.RawMessage
		Info    pageInfo `json:"result_info"`
	}
	if c.token == "" || !validID.MatchString(c.account) || !validID.MatchString(c.zone) || !validID.MatchString(c.tunnel) {
		return pageInfo{}, errors.New("Cloudflare management credentials and IDs are required")
	}
	var body io.Reader
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return pageInfo{}, errors.New("invalid Cloudflare request")
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return pageInfo{}, errors.New("invalid Cloudflare request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return pageInfo{}, errors.New("Cloudflare request interrupted or timed out")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return pageInfo{}, fmt.Errorf("Cloudflare API returned HTTP %d", resp.StatusCode)
	}
	const maxSize = 8 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(b) > maxSize || json.Unmarshal(b, &response) != nil || !response.Success {
		return pageInfo{}, errResponse
	}
	if result != nil && (bytes.Equal(response.Result, []byte("null")) || json.Unmarshal(response.Result, result) != nil) {
		return pageInfo{}, errResponse
	}
	return response.Info, nil
}

func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out := []T{}
	for page := 1; page <= 500; page++ {
		var batch []T
		info, err := c.request(ctx, "GET", fmt.Sprintf("%s?page=%d&per_page=50", path, page), nil, &batch)
		if err != nil {
			return nil, err
		}
		if info.Page != 0 && info.Page != page {
			return nil, errResponse
		}
		out = append(out, batch...)
		if info.TotalPages > 0 {
			if page == info.TotalPages && (info.TotalCount == 0 || info.TotalCount == len(out)) {
				return out, nil
			}
		} else if info.TotalCount > 0 {
			if len(out) == info.TotalCount {
				return out, nil
			}
		} else if len(batch) < 50 && (info.PerPage == 0 || len(batch) < info.PerPage) {
			return out, nil
		}
		if len(batch) == 0 {
			return nil, errResponse
		}
	}
	return nil, errors.New("too many Cloudflare resources to inspect safely")
}

type Policy struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Decision string `json:"decision"`
}

type policyState struct {
	Policy
	Reusable *bool           `json:"reusable"`
	Updated  string          `json:"updated_at"`
	Include  json.RawMessage `json:"include"`
	Require  json.RawMessage `json:"require"`
	Exclude  json.RawMessage `json:"exclude"`
}

func (p policyState) access() string {
	if !validID.MatchString(p.ID) || (p.Reusable != nil && !*p.Reusable) {
		return ""
	}
	switch p.Decision {
	case "allow", "non_identity":
		return "protected"
	case "bypass":
		return "public"
	}
	return ""
}

func (c *Client) Policies(ctx context.Context) ([]Policy, error) {
	policies, err := list[policyState](ctx, c, c.access()+"/policies")
	if err != nil {
		return nil, err
	}
	out := []Policy{}
	for _, p := range policies {
		if p.access() != "" {
			out = append(out, p.Policy)
		}
	}
	return out, nil
}
