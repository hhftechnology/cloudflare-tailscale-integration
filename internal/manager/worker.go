package manager

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

type remoteWorker struct {
	client *advanced.Client
	status sync.Map
}

func NewWorker() worker {
	socket := os.Getenv("CTI_AGENT_SOCKET")
	if socket == "" {
		return nil
	}
	return &remoteWorker{client: advanced.NewClient(socket)}
}

func (w *remoteWorker) Status(id string) string {
	if v, ok := w.status.Load(id); ok {
		return v.(string)
	}
	return "stopped"
}

func (w *remoteWorker) Set(ctx context.Context, x Connector, c Config, restart bool) error {
	q := advanced.Request{ID: x.ID, Operation: advanced.Stop}
	if c.connector(x.ID).ID == "" {
		q.Operation = advanced.Remove
	} else if x.Enabled {
		q.Operation = advanced.Run
		if restart {
			q.Operation = advanced.Restart
		}
		prefixes := strings.Split(x.AdvertiseRoutes, ",")
		for i, v := range prefixes {
			prefixes[i] = strings.TrimSpace(v)
		}
		q.Settings = &advanced.Settings{Hostname: x.Hostname, AuthKey: x.AuthKey, SSH: x.SSH, ExitNode: x.ExitNode, AcceptRoutes: x.AcceptRoutes, AcceptDNS: x.AcceptDNS, AdvertiseRoutes: strings.Join(prefixes, ",")}
		for _, r := range c.bindings(x.ID) {
			addr, err := destination(c.service(r.ServiceID).Target)
			if err != nil {
				return withConnectorFailure(settingsInvalid, err)
			}
			if r.Port < 1 || r.Port > 65535 {
				return withConnectorFailure(settingsInvalid, errors.New("invalid worker port"))
			}
			q.Settings.Routes = append(q.Settings.Routes, advanced.Route{Port: uint16(r.Port), Target: addr})
		}
	}
	if err := w.client.Set(ctx, q); err != nil {
		if errors.Is(err, advanced.ErrInvalidSettings) {
			return withConnectorFailure(settingsInvalid, err)
		}
		return withConnectorFailure(agentUnavailable, err)
	}
	if q.Settings == nil {
		w.status.Delete(x.ID)
	} else {
		w.status.Store(x.ID, "active")
	}
	return nil
}

// WorkerHealth runs only on request; periodic state polls never hit Docker.
func (r *Runtime) WorkerHealth(ctx context.Context, id string) advanced.Health {
	if w, ok := r.worker.(*remoteWorker); ok {
		return w.client.Health(ctx, id)
	}
	return advanced.Health{Status: "unavailable"}
}
