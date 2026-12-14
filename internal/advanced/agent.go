package advanced

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type agent struct {
	engine
	dir, installation, image, network, controlURL string
	mu                                            sync.Mutex
}

// Sync the pending operation before asking Docker to create a resource.
func save(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (a *agent) persist(r record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return save(filepath.Join(a.dir, r.Worker+".json"), b)
}

func (a *agent) load(id string) (record, error) {
	var r record
	b, err := os.ReadFile(filepath.Join(a.dir, id+".json"))
	if err != nil {
		return r, err
	}
	if json.Unmarshal(b, &r) != nil || r.Installation != a.installation || r.Worker != id ||
		!identifier.MatchString(r.Nonce) || !identifier.MatchString(r.Volume) ||
		r.Container != "" && !containerID.MatchString(r.Container) || !imageID.MatchString(r.Template.Image) {
		return record{}, errOwnership
	}
	return r, nil
}

func (a *agent) set(ctx context.Context, q Request) error {
	if !q.valid() {
		return errors.New("invalid worker request")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	var desired template
	var launch Launch
	if s := q.Settings; s != nil {
		launch = Launch{*s, a.controlURL}
		data, err := json.Marshal(launch)
		if err != nil {
			return err
		}
		desired = template{a.image, a.network, fmt.Sprintf("%x", sha256.Sum256(data)), s.NeedsTUN(), s.SSH, s.ExitNode || s.AdvertiseRoutes != ""}
	}
	r, err := a.load(q.ID)
	if errors.Is(err, os.ErrNotExist) {
		if q.Settings == nil {
			return nil
		} // already gone, no Docker access
		r = record{Installation: a.installation, Worker: q.ID, Volume: rand.Text(), Nonce: rand.Text(), Template: desired}
		if err = a.persist(r); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	c, err := a.inspect(ctx, r)
	if err != nil && !errors.Is(err, errMissing) {
		return err
	}
	found := err == nil
	if found && r.Container == "" {
		// Resume only an exact, nonce-bound create from the pending record.
		r.Container = c.ID
		if err = a.persist(r); err != nil {
			return err
		}
	}
	if found || q.Settings != nil {
		if err = a.volume(ctx, r, !r.VolumeReady && !found); err != nil {
			return err
		}
		if !r.VolumeReady {
			r.VolumeReady = true
			if err = a.persist(r); err != nil {
				return err
			}
		}
	}
	if found && c.State.Running {
		if q.Operation == Run && r.Template == desired && c.State.Health.Status != "unhealthy" {
			return a.ready(ctx, r)
		}
		if err = a.call(ctx, "POST", "/containers/"+r.Container+"/stop?t=5", nil, nil); err != nil {
			return err
		}
	}
	if q.Operation == Stop {
		return nil
	}
	if found && (q.Operation == Remove || r.Template != desired) {
		if _, err = a.inspect(ctx, r); err != nil {
			return err
		}
		if err = a.call(ctx, "DELETE", "/containers/"+r.Container, nil, nil); err != nil {
			return err
		}
		found = false
	}
	if q.Operation == Remove {
		// Keep the labeled volume for deliberate offline recovery. A new
		// connector with the same editable ID never inherits this identity.
		return os.Rename(filepath.Join(a.dir, q.ID+".json"), filepath.Join(a.dir, "retired-"+r.Volume+".record"))
	}
	if !found {
		if r.Container != "" || r.Template != desired {
			r.Nonce, r.Container, r.Template = rand.Text(), "", desired
			if err = a.persist(r); err != nil {
				return err
			}
		}
		var created struct{ ID string }
		if err = a.call(ctx, "POST", "/containers/create?name="+r.name(), r.spec(), &created); err != nil {
			return err
		}
		if !containerID.MatchString(created.ID) {
			return errOwnership
		}
		r.Container = created.ID
		if err = a.persist(r); err != nil {
			return err
		}
	}
	if _, err = a.inspect(ctx, r); err != nil {
		return err
	}
	if err = a.bootstrap(ctx, r, launch); err != nil {
		return err
	}
	if _, err = a.inspect(ctx, r); err != nil {
		return err
	}
	if err = a.call(ctx, "POST", "/containers/"+r.Container+"/start", nil, nil); err != nil {
		return err
	}
	return a.ready(ctx, r)
}

func (a *agent) ready(ctx context.Context, r record) error {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		c, err := a.inspect(ctx, r)
		if err != nil {
			return err
		}
		if !c.State.Running || c.State.Health.Status == "unhealthy" {
			return errors.New("worker failed to start")
		}
		if c.State.Health.Status == "healthy" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func Serve() error {
	return serve("/data", "/run/control/agent.sock", unixClient("/var/run/docker.sock"), net.Listen)
}

func serve(dir, socket string, dockerClient *http.Client, listen func(string, string) (net.Listener, error)) error {
	image, network := os.Getenv("CTI_WORKER_IMAGE"), os.Getenv("CTI_WORKER_NETWORK")
	if !imageID.MatchString(image) || !identifier.MatchString(network) || network == "host" || network == "none" || network == "bridge" || network == "default" {
		return errors.New("set CTI_WORKER_IMAGE to an immutable local image ID and CTI_WORKER_NETWORK to a dedicated bridge")
	}
	lock, err := os.OpenFile(dir+"/lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	id, err := os.ReadFile(dir + "/installation")
	if errors.Is(err, os.ErrNotExist) {
		id = []byte(rand.Text())
		err = save(dir+"/installation", id)
	}
	if err != nil || !identifier.Match(id) {
		return errOwnership
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	docker, err := negotiateEngine(ctx, dockerClient)
	cancel()
	if err != nil {
		return err
	}
	a := agent{engine: docker, dir: dir, installation: string(id), image: image, network: network, controlURL: os.Getenv("CTI_TS_CONTROL_URL")}
	key := rand.Text() + rand.Text()
	if err = save(filepath.Join(filepath.Dir(socket), "agent.key"), []byte(key)); err != nil {
		return err
	}
	if err = os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := listen("unix", socket)
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	srv := http.Server{Handler: handler(key, a.set, a.health), ReadTimeout: 5 * time.Second, WriteTimeout: 65 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
	return srv.Serve(ln)
}
