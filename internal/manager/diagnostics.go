package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	diagnosticLimit       = 100
	tunnelDiagnosticLimit = 20
	diagnosticConnectors  = 128
	cloudflaredLineLimit  = 4096
)

type DiagnosticEvent struct {
	At      time.Time `json:"at"`
	LastAt  time.Time `json:"lastAt"`
	Code    string    `json:"code"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Count   uint64    `json:"count"`
	RouteID string    `json:"routeId,omitempty"`
}

type ConnectorDiagnostics struct {
	Logs         []string          `json:"logs"`
	Events       []DiagnosticEvent `json:"events"`
	LastError    *DiagnosticEvent  `json:"lastError,omitempty"`
	TunnelEvents []DiagnosticEvent `json:"tunnelEvents"`
}

type connectorLog struct {
	events    []DiagnosticEvent
	tunnel    []DiagnosticEvent
	updatedAt time.Time
	lastError *DiagnosticEvent
}

func (r *Runtime) record(id, code, level, message, routeID string) {
	// Connector and route IDs are constrained non-secret identifiers. Never
	// attach project names, user identities, targets, tokens, or raw errors.
	if !identifier.MatchString(id) || (routeID != "" && !identifier.MatchString(routeID)) {
		return
	}
	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.logs[id] == nil {
		if len(r.logs) >= diagnosticConnectors {
			var oldest time.Time
			var victim string
			for key, log := range r.logs {
				at := log.updatedAt
				if victim == "" || at.Before(oldest) {
					oldest, victim = at, key
				}
			}
			delete(r.logs, victim)
		}
		r.logs[id] = &connectorLog{}
	}
	h := r.logs[id]
	now := time.Now().UTC()
	h.updatedAt = now
	events, limit := &h.events, diagnosticLimit
	if strings.HasPrefix(code, "cloudflare_") {
		events, limit = &h.tunnel, tunnelDiagnosticLimit
	}
	e := DiagnosticEvent{At: now, LastAt: now, Code: code, Level: level, Message: message, Count: 1, RouteID: routeID}
	if len(*events) > 0 {
		tail := &(*events)[len(*events)-1]
		if tail.Code == code && tail.Level == level && tail.Message == message && tail.RouteID == routeID {
			tail.Count++
			tail.LastAt = now
			if level == "error" {
				saved := *tail
				h.lastError = &saved
			}
			return
		}
	}
	if len(*events) == limit {
		copy(*events, (*events)[1:])
		*events = (*events)[:limit-1]
	}
	*events = append(*events, e)
	if level == "error" {
		h.lastError = &e
	}
}

func (r *Runtime) Diagnostics(id string) ConnectorDiagnostics {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	out := ConnectorDiagnostics{Logs: []string{}, Events: []DiagnosticEvent{}, TunnelEvents: []DiagnosticEvent{}}
	if h := r.logs[id]; h != nil {
		out.Events = append(out.Events, h.events...)
		out.TunnelEvents = append(out.TunnelEvents, h.tunnel...)
		if h.lastError != nil {
			e := *h.lastError
			out.LastError = &e
		}
		merged := append(slices.Clone(out.Events), out.TunnelEvents...)
		slices.SortStableFunc(merged, func(a, b DiagnosticEvent) int { return a.At.Compare(b.At) })
		if len(merged) > diagnosticLimit {
			merged = merged[len(merged)-diagnosticLimit:]
		}
		for _, e := range merged {
			line := e.At.Format(time.RFC3339) + " " + e.Message
			if e.Count > 1 {
				line += fmt.Sprintf(" (×%d)", e.Count)
			}
			out.Logs = append(out.Logs, line)
		}
	}
	return out
}

// cloudflaredDiagnostics consumes bounded JSON lines but emits only exact
// classifications. No child-controlled data ever leaves this writer.
type cloudflaredDiagnostics struct {
	line    []byte
	discard bool
	emit    func(code, level, message string)
}

func (d *cloudflaredDiagnostics) Write(p []byte) (int, error) {
	for start := 0; start < len(p); {
		end := bytes.IndexByte(p[start:], '\n')
		complete := end >= 0
		if complete {
			end += start
		} else {
			end = len(p)
		}
		if !d.discard {
			if len(d.line)+end-start <= cloudflaredLineLimit {
				d.line = append(d.line, p[start:end]...)
			} else {
				d.discard = true
			}
		}
		if complete {
			if !d.discard {
				d.classify()
			}
			clear(d.line)
			d.line = d.line[:0]
			d.discard = false
			end++
		}
		start = end
	}
	return len(p), nil
}

func (d *cloudflaredDiagnostics) classify() {
	var entry struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(d.line, &entry) != nil {
		return
	}
	switch entry.Message {
	case "Registered tunnel connection":
		d.emit("cloudflare_connected", "info", "Cloudflare registered a tunnel connection")
	case "Unable to reach the origin service", "Unable to reach the origin service. The service may be down or it may not be responding to traffic from cloudflared":
		d.emit("cloudflare_origin_unreachable", "error", "Cloudflare could not reach the origin")
	case "Failed to serve tunnel connection", "Failed to dial a quic connection":
		d.emit("cloudflare_edge_unreachable", "warn", "Cloudflare tunnel connection could not be established or was interrupted")
	case "Updated to new configuration":
		d.emit("cloudflare_configuration_updated", "info", "Cloudflare updated the tunnel configuration")
	}
}

func (r *Runtime) operatorAction(id, action string) {
	switch action {
	case "start":
		r.record(id, "start_requested", "info", "Start requested", "")
	case "stop":
		r.record(id, "stop_requested", "info", "Stop requested", "")
	case "restart":
		r.record(id, "restart_requested", "info", "Restart requested", "")
	}
}
