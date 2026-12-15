package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
	cf "github.com/hhftechnology/cloudflare-tailscale-integration/internal/cloudflare"
	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/updates"
	_ "modernc.org/sqlite"
)

type Server struct {
	Updates *updates.Checker
	Handler *http.ServeMux
	Auth    *auth.Auth
	Runtime *Runtime
	*store
	key        []byte
	provider   func(Connector) tunnelProvider
	edit       sync.RWMutex
	controls   sync.Map
	pauseWrite sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	background sync.WaitGroup
}
type system struct {
	Current     Config
	Draft       *Config
	Owner       string
	Adoption    map[string]cf.Snapshot
	Review      *review
	History     []Operation
	Last        *job
	Paused      map[string]bool
	Notices     []string
	LegacyDraft bool
}
type review struct {
	ID      string
	Version int
	Actor   string
	At      time.Time
	Public  []string
	Remote  map[string]cf.Snapshot
}
type result struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type Operation struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Results   []result  `json:"results"`
}
type job struct {
	DraftID   string
	Previous  Config
	Review    review
	Confirmed bool
	Done      map[string]bool
}
type problem struct {
	status  int
	message string
}

func (p problem) Error() string { return p.message }
func conflict(msg string) error { return problem{409, msg} }
func invalid(msg string) error  { return problem{400, msg} }

var denied = problem{403, "Permission denied"}
var missing = problem{404, "Resource not found"}

func Open(dir string, key []byte) (*Server, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "manager.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	if _, err = db.Exec("PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;"); err != nil {
		return nil, err
	}
	st, err := newStore(db, key)
	if err != nil {
		return nil, err
	}
	a, err := auth.New(db, derive(key, "auth"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{Handler: http.NewServeMux(), Auth: a, Runtime: NewRuntime(dir), store: st, key: derive(key, "cloudflare"), ctx: ctx, cancel: cancel}
	defer func() {
		if !ok {
			cancel()
		}
	}()
	var state system
	err = s.get("state", &state)
	if errors.Is(err, sql.ErrNoRows) {
		state = system{Current: empty(), History: []Operation{}, Paused: map[string]bool{}}
		err = s.save(&state)
	}
	if err != nil {
		return nil, err
	}
	dirty := false
	if state.Paused == nil {
		state.Paused = make(map[string]bool)
		dirty = true
	}
	if state.Last != nil && state.Last.Done == nil {
		state.Last.Done = make(map[string]bool)
		dirty = true
	}
	if len(state.History) > 0 && state.History[0].Status == "running" {
		state.History[0].Status = "interrupted"
		dirty = true
	}
	if dirty {
		if err = s.save(&state); err != nil {
			return nil, err
		}
	}
	s.Updates = updates.New()
	s.routes()
	ok = true
	return s, nil
}
func (s *Server) Close()                { s.cancel(); s.background.Wait(); s.Runtime.Close(); s.db.Close() }
func (s *Server) save(st *system) error { return s.put("state", st) }
func (s *Server) Restore() error {
	var st system
	if err := s.get("state", &st); err != nil {
		return err
	}
	s.edit.Lock()
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		defer s.edit.Unlock()
		if j := st.Last; j != nil && len(st.History) > 0 && st.History[0].Status != "success" {
			for _, old := range j.Previous.Connectors {
				if old.Kind != "advanced" || st.Current.connector(old.ID).ID != "" || j.Done[old.ID] {
					continue
				}
				old.Enabled = false
				err := s.Runtime.Set(s.ctx, old, st.Current, false)
				j.Done[old.ID] = err == nil
				if err == nil {
					for i, res := range st.History[0].Results {
						if res.ID == old.ID {
							st.History[0].Results[i].Status = "success"
							st.History[0].Results[i].Error = ""
						}
					}
				}
			}
		}
		var starting sync.WaitGroup
		slots := make(chan struct{}, 4)
		var results sync.Mutex
		restored, failed := 0, 0
		for _, c := range st.Current.Connectors {
			if s.ctx.Err() != nil {
				break
			}
			if st.Paused[c.ID] {
				c.Enabled = false
			}
			if c.Enabled || c.Kind == "advanced" {
				slots <- struct{}{}
				starting.Go(func() {
					defer func() { <-slots }()
					err := s.Runtime.Set(s.ctx, c, st.Current, false)
					results.Lock()
					defer results.Unlock()
					if err == nil {
						restored++
					} else {
						failed++
						if st.Last != nil {
							st.Last.Done[c.ID] = false
						}
					}
				})
			}
		}
		starting.Wait()
		persisted := st.Last == nil || s.save(&st) == nil
		slog.Info("Connector restore finished", "event", "restore_complete", "restored", restored, "failed", failed, "journal_saved", persisted, "canceled", s.ctx.Err() != nil)
	}()
	return nil
}
func jsonBody(r *http.Request, x any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(x); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return invalid("Invalid request body")
	}
	return nil
}

type reply = map[string]any

func (s *Server) routes() {
	m := s.Handler
	s.Auth.Register(m)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if s.db.PingContext(r.Context()) != nil {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte("ok"))
	})
	for pattern, action := range map[string]string{
		"GET /api/v1/updates": "updates", "POST /api/v1/updates": "checkUpdates",
		"GET /api/v1/state": "state", "POST /api/v1/draft": "draft", "POST /api/v1/legacy": "legacy",
		"POST /api/v1/drafts/{id}/preview": "preview", "POST /api/v1/drafts/{id}/discard": "discard",
		"POST /api/v1/drafts/{id}/apply": "apply", "POST /api/v1/operations/{id}/retry": "retry",
		"GET /api/v1/connectors/{id}/policies": "policies", "GET /api/v1/connectors/{id}/logs": "logs",
		"POST /api/v1/connectors/{id}/import": "import", "POST /api/v1/connectors/{id}/adopt": "adopt",
		"POST /api/v1/connectors/{id}/start": "start", "POST /api/v1/connectors/{id}/stop": "stop",
		"POST /api/v1/connectors/{id}/restart": "restart",
	} {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
			u, ok := s.Auth.Authorize(w, r)
			if !ok {
				return
			}
			data, err := s.dispatch(r, u, action)
			if err != nil {
				p := problem{500, "Operation could not be saved"}
				errors.As(err, &p)
				w.WriteHeader(p.status)
				data = reply{"error": p.message}
			}
			json.NewEncoder(w).Encode(data)
		})
	}
}
func operatorAction(action string) bool {
	switch action {
	case "draft", "preview", "apply", "discard", "retry", "restart":
		return true
	default:
		return false
	}
}

func (s *Server) dispatch(r *http.Request, u *auth.User, action string) (any, error) {
	id := r.PathValue("id")
	admin := u.Role == "admin"
	if !admin && u.Role != "operator" && u.Role != "viewer" {
		return nil, denied
	}
	if action == "updates" || action == "checkUpdates" {
		if action == "checkUpdates" {
			if !admin {
				return nil, denied
			}
			s.Updates.Start(s.ctx)
		}
		return s.Updates.Status(), nil
	}
	if action != "state" && action != "logs" {
		if !admin && (u.Role != "operator" || !operatorAction(action)) {
			return nil, denied
		}
		if action == "start" || action == "stop" || action == "restart" {
			if !s.edit.TryRLock() {
				return nil, conflict("Configuration change in progress")
			}
			defer s.edit.RUnlock()
			if _, busy := s.controls.LoadOrStore(id, true); busy {
				return nil, conflict("Connector operation in progress")
			}
			defer s.controls.Delete(id)
		} else if !s.edit.TryLock() {
			if action == "apply" {
				var st system
				var input applyInput
				if s.get("state", &st) == nil && st.Last != nil && len(st.History) > 0 && st.Last.DraftID == id && st.Last.Review.Actor == u.ID && jsonBody(r, &input) == nil && input.ReviewID == st.Last.Review.ID {
					return st.History[0], nil
				}
			}
			return nil, conflict("Operation in progress. Wait for it to finish.")
		} else {
			defer s.edit.Unlock()
		}
	}
	var st system
	if err := s.get("state", &st); err != nil {
		return nil, err
	}
	c := st.Current
	migrate := c.Version == 0 && !st.LegacyDraft && LegacyConfigured()
	if migrate && (action == "draft" || action == "preview" || action == "apply" || action == "adopt") {
		return nil, conflict("Migration required. An admin must import legacy settings in Services before editing routes.")
	}
	if action == "state" {
		view := redact(c)
		for i := range view.Connectors {
			x := &view.Connectors[i]
			x.Status = s.Runtime.Status(x.ID)
		}
		for i := range view.Routes {
			rt := &view.Routes[i]
			rt.Status = s.Runtime.Status(rt.ConnectorID)
			if len(st.History) > 0 {
				for _, v := range st.History[0].Results {
					if v.ID == rt.ID && v.Status != "success" {
						rt.Status = v.Status
						rt.Error = v.Error
					}
				}
			}
		}
		out := reply{"services": view.Services, "connectors": view.Connectors, "routes": view.Routes, "version": c.Version, "operations": st.History, "updates": s.Updates.Status()}
		if migrate {
			out["migrationRequired"] = true
		}
		if st.Draft != nil && (u.ID == st.Owner || admin) {
			out["draft"] = redact(*st.Draft)
		}
		return out, nil
	}
	if action == "logs" {
		connector := c.connector(id)
		if connector.ID == "" {
			return nil, missing
		}
		var health *advanced.Health
		if connector.Kind == "advanced" {
			value := s.Runtime.WorkerHealth(r.Context(), id)
			health = &value
		}
		return struct {
			ConnectorDiagnostics
			WorkerHealth *advanced.Health `json:"workerHealth,omitempty"`
		}{s.Runtime.Diagnostics(id), health}, nil
	}
	if action == "apply" && st.Last != nil && len(st.History) > 0 && st.Last.DraftID == id && st.Last.Review.Actor == u.ID {
		var input applyInput
		if err := jsonBody(r, &input); err != nil {
			return nil, err
		}
		if input.ReviewID == st.Last.Review.ID {
			return st.History[0], nil
		}
		return nil, conflict("Review expired")
	}
	if len(st.History) > 0 && st.History[0].Status == "running" {
		return nil, conflict("Application in progress")
	}
	if st.Draft != nil && st.Owner != u.ID && !admin {
		return nil, conflict("Another user has a draft")
	}
	switch action {
	case "draft":
		var d Config
		if err := jsonBody(r, &d); err != nil {
			return nil, err
		}
		prev := c
		if st.Draft != nil {
			prev = *st.Draft
		}
		if d.ID != prev.ID || d.Version != c.Version {
			return nil, conflict("Configuration changed. Reload the latest revision.")
		}
		if err := clean(&d, prev); err != nil {
			return nil, invalid(err.Error())
		}
		if err := s.Runtime.enrollment(c, d); err != nil {
			return nil, invalid(err.Error())
		}
		if !admin && !privateOnly(c, d) {
			return nil, denied
		}
		return s.draft(&st, d, u)
	case "legacy":
		if c.Version != 0 || st.Draft != nil {
			return nil, conflict("Initial import only")
		}
		d, warnings, err := Legacy()
		if err != nil {
			return nil, invalid(err.Error())
		}
		if migrate && len(d.Connectors) == 0 {
			return nil, invalid("No enabled providers. Check ENABLE_TAILSCALE and ENABLE_CLOUDFLARE or remove unused legacy variables for a clean installation.")
		}
		st.LegacyDraft = true
		st.Notices = warnings
		return s.draft(&st, d, u)
	case "preview", "discard", "apply":
		if st.Draft == nil || st.Draft.ID != id || st.Draft.Version != c.Version {
			return nil, conflict("Draft expired. Reload to review.")
		}
		if !admin && !privateOnly(c, *st.Draft) {
			return nil, denied
		}
		if action == "discard" {
			st.Draft = nil
			st.LegacyDraft = false
			st.Review = nil
			st.Adoption = nil
			st.Notices = nil
			return reply{}, s.save(&st)
		}
		if action == "preview" {
			return s.preview(r.Context(), &st, u)
		}
		return s.apply(r, &st, u)
	case "retry":
		if len(st.History) == 0 || st.History[0].ID != id || st.Last == nil || st.History[0].Status == "success" {
			return nil, conflict("Only the latest incomplete operation can be retried")
		}
		if !admin && (u.ID != st.Last.Review.Actor || !privateOnly(st.Last.Previous, c)) {
			return nil, denied
		}
		return s.queue(&st)
	}
	x := c.connector(id)
	if action == "policies" && st.Draft != nil {
		x = st.Draft.connector(id)
	}
	if x.ID == "" {
		return nil, missing
	}
	switch action {
	case "start", "stop", "restart":
		if action == "restart" && (!x.Enabled || st.Paused[id]) {
			return nil, conflict("Start the connector before restarting it")
		}
		if action == "start" && !x.Enabled {
			return nil, conflict("Enable this connector in a reviewed draft first")
		}
		if action == "stop" {
			x.Enabled = false
		}
		if err := s.Runtime.Set(r.Context(), x, c, action == "restart"); err != nil {
			return nil, conflict(err.Error())
		}
		// Independent connector operations may finish in either order.
		s.pauseWrite.Lock()
		defer s.pauseWrite.Unlock()
		var current system
		if err := s.get("state", &current); err != nil {
			return nil, err
		}
		if current.Paused == nil {
			current.Paused = make(map[string]bool)
		}
		current.Paused[id] = action == "stop"
		s.Runtime.operatorAction(id, action)
		return reply{}, s.save(&current)
	case "policies", "import", "adopt":
		if x.Kind != "cloudflare" {
			return nil, missing
		}
		return s.tunnelAction(r, &st, u, x, action)
	}
	return nil, missing
}
func (s *Server) draft(st *system, d Config, u *auth.User) (any, error) {
	d.ID = uid()
	d.Version = st.Current.Version
	st.Draft = &d
	st.Owner = u.ID
	st.Review = nil
	return reply{"id": d.ID, "warnings": st.Notices}, s.save(st)
}
