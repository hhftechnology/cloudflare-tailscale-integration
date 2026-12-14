package advanced

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Health exposes only a fixed Docker state, never Docker output, names or data.
type Health struct {
	Status string `json:"status"`
}

const healthPrefix = "/v1/health/"

func (a *agent) health(ctx context.Context, id string) (Health, error) {
	if !identifier.MatchString(id) {
		return Health{}, errOwnership
	}
	// Records are atomically replaced. During a concurrent replacement,
	// inspect either verifies the exact recorded container or fails closed.
	record, err := a.load(id)
	if errors.Is(err, os.ErrNotExist) {
		return Health{"missing"}, nil
	}
	if err != nil {
		return Health{}, err
	}
	container, err := a.inspect(ctx, record)
	if errors.Is(err, errMissing) {
		return Health{"missing"}, nil
	}
	if err != nil {
		return Health{}, err
	}
	if !container.State.Running {
		return Health{"stopped"}, nil
	}
	switch container.State.Health.Status {
	case "starting", "healthy", "unhealthy":
		return Health{container.State.Health.Status}, nil
	case "", "none":
		return Health{"running"}, nil
	default:
		return Health{"unavailable"}, nil
	}
}

func serveHealth(w http.ResponseWriter, r *http.Request, health func(context.Context, string) (Health, error)) {
	id := strings.TrimPrefix(r.URL.Path, healthPrefix)
	if r.Method != http.MethodGet || r.RequestURI != healthPrefix+id || !identifier.MatchString(id) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	value, err := health(ctx, id)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(value)
}

func (c *Client) Health(ctx context.Context, id string) Health {
	failure := Health{"unavailable"}
	if !identifier.MatchString(id) {
		return failure
	}
	key, err := os.ReadFile(c.keyPath)
	if err != nil || len(key) < 32 {
		return failure
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent"+healthPrefix+id, nil)
	if err != nil {
		return failure
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	res, err := c.client.Do(req)
	if err != nil {
		return failure
	}
	defer res.Body.Close()
	var value Health
	decoder := json.NewDecoder(io.LimitReader(res.Body, 1024))
	decoder.DisallowUnknownFields()
	if res.StatusCode != http.StatusOK || decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return failure
	}
	switch value.Status {
	case "missing", "stopped", "starting", "healthy", "unhealthy", "running":
		return value
	default:
		return failure
	}
}
