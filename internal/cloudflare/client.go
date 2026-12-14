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
	"strconv"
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

func retryDelay(resp *http.Response, attempt int) (time.Duration, bool) {
	if attempt >= 2 {
		return 0, false
	}
	switch resp.StatusCode {
	case 429, 500, 502, 503, 504:
	default:
		return 0, false
	}
	delay := 250 * time.Millisecond << attempt
	if value := resp.Header.Get("Retry-After"); value != "" {
		if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
			delay = time.Duration(seconds) * time.Second
		} else if until, err := http.ParseTime(value); err == nil {
			delay = max(0, time.Until(until))
		}
	}
	// Defer long waits to the operator instead of retrying too early.
	return delay, delay <= 5*time.Second
}

type apiError struct {
	Code int `json:"code"`
}

func providerError(status int, codes []apiError) error {
	if status >= 200 && status < 300 {
		if len(codes) > 0 && codes[0].Code > 0 {
			return fmt.Errorf("Cloudflare rejected the request (code %d); check request settings", codes[0].Code)
		}
		return errors.New("Cloudflare rejected the request; check request settings")
	}
	hint := map[int]string{400: "check request settings", 401: "check token validity", 403: "check token permissions and account scope", 404: "check resource IDs", 429: "rate limited, retry later"}[status]
	if hint == "" {
		hint = "check Cloudflare status and configuration"
	}
	if len(codes) > 0 && codes[0].Code > 0 {
		return fmt.Errorf("Cloudflare API returned HTTP %d (code %d), %s", status, codes[0].Code, hint)
	}
	return fmt.Errorf("Cloudflare API returned HTTP %d, %s", status, hint)
}

// Neither a provider error body nor a transport error (which may contain
// request details) belongs in a persisted operation or browser response.
func (c *Client) request(ctx context.Context, method, path string, data, result any) (pageInfo, error) {
	var response struct {
		Success bool
		Result  json.RawMessage
		Info    pageInfo   `json:"result_info"`
		Errors  []apiError `json:"errors"`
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
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		resp, err = c.http.Do(req)
		if err != nil {
			return pageInfo{}, errors.New("Cloudflare request interrupted or timed out")
		}
		if method != http.MethodGet {
			break
		}
		delay, retry := retryDelay(resp, attempt)
		if !retry {
			break
		}
		resp.Body.Close()
		select {
		case <-ctx.Done():
			return pageInfo{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&response)
		return pageInfo{}, providerError(resp.StatusCode, response.Errors)
	}
	const maxSize = 8 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(b) > maxSize || json.Unmarshal(b, &response) != nil {
		return pageInfo{}, errResponse
	}
	if !response.Success {
		return pageInfo{}, providerError(resp.StatusCode, response.Errors)
	}
	if result != nil && (bytes.Equal(response.Result, []byte("null")) || json.Unmarshal(response.Result, result) != nil) {
		return pageInfo{}, errResponse
	}
	return response.Info, nil
}

func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out, err := listPages[T](ctx, c, path)
	if errors.Is(err, errPagination) {
		return listPages[T](ctx, c, path)
	}
	return out, err
}

var errPagination = errors.New("Cloudflare list changed during pagination, refresh and retry")

func listPages[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	size := 50
	if path == c.dns() {
		size = 100
	}
	out := []T{}
	total := 0
	for page := 1; page <= 500; page++ {
		var batch []T
		info, err := c.request(ctx, "GET", fmt.Sprintf("%s?page=%d&per_page=%d", path, page, size), nil, &batch)
		if err != nil {
			return nil, err
		}
		if info.Page != 0 && info.Page != page {
			return nil, errResponse
		}
		out = append(out, batch...)
		if info.TotalCount > 0 {
			if total > 0 && total != info.TotalCount {
				return nil, errPagination
			}
			total = info.TotalCount
		}
		if info.PerPage > 0 {
			size = info.PerPage
		}
		if info.TotalPages > 0 {
			if page >= info.TotalPages {
				if page != info.TotalPages || total != 0 && total != len(out) {
					return nil, errPagination
				}
				return out, nil
			}
		} else if total > 0 {
			if len(out) == total {
				return out, nil
			}
		} else if len(batch) < size {
			return out, nil
		}
		if len(batch) == 0 || total > 0 && len(out) > total {
			return nil, errPagination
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
	case "allow":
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
