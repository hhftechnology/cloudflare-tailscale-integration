package advanced

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	imageID      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	containerID  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errMissing   = errors.New("Docker resource missing")
	errOwnership = errors.New("worker ownership or template mismatch, manual inspection required")
)

// Only fixed Docker endpoints and internally generated resource names reach call.
const (
	minDockerAPI = 44 // Docker Engine 25.0
	maxDockerAPI = 47 // Highest API covered by the worker contract.
)

type engine struct {
	client *http.Client
	api    string
}

func negotiateEngine(ctx context.Context, client *http.Client) (engine, error) {
	var v struct{ APIVersion, MinAPIVersion string }
	e := engine{client: client}
	if err := e.call(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		return engine{}, fmt.Errorf("check Docker Engine API on the local socket: %w", err)
	}
	parse := func(v string) (int, bool) {
		minor, ok := strings.CutPrefix(v, "1.")
		if !ok || len(minor) < 1 || len(minor) > 3 {
			return 0, false
		}
		n, err := strconv.ParseUint(minor, 10, 10)
		return int(n), err == nil && strconv.FormatUint(n, 10) == minor
	}
	upper, valid := parse(v.APIVersion)
	lower := 0
	if v.MinAPIVersion != "" {
		var ok bool
		lower, ok = parse(v.MinAPIVersion)
		valid = valid && ok
	}
	selected := min(upper, maxDockerAPI)
	if !valid || selected < minDockerAPI || selected < lower {
		return engine{}, errors.New("incompatible Docker Engine API: advanced workers require a daemon that supports API 1.44–1.47 (Docker Engine 25.0 or newer)")
	}
	e.api = "/v1." + strconv.Itoa(selected)
	return e, nil
}

func (e engine) call(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	mime := "application/json"
	// The version endpoint is deliberately unversioned.
	if e.api == "" && (method != http.MethodGet || path != "/version") {
		return errors.New("Docker API has not been negotiated")
	}
	if archive, ok := input.(*bytes.Buffer); ok {
		body = archive
		mime = "application/x-tar"
	} else if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+e.api+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mime)
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return errMissing
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusBadRequest && e.api != "" {
			return fmt.Errorf("Docker rejected the request using API %s (HTTP 400); check daemon compatibility and worker settings", strings.TrimPrefix(e.api, "/v"))
		}
		return fmt.Errorf("Docker returned HTTP %d", resp.StatusCode)
	}
	if output != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(output)
	}
	return nil
}

type device struct{ PathOnHost, PathInContainer, CgroupPermissions string }
type mount struct{ Type, Source, Target string }
type constraints struct {
	NetworkMode                  string
	CapDrop, CapAdd, SecurityOpt []string
	Devices                      []device
	Mounts                       []mount
	Tmpfs, Sysctls               map[string]string
	ReadonlyRootfs, Privileged   bool
	Memory, NanoCpus, PidsLimit  int64
	Binds, VolumesFrom           []string
	PidMode, IpcMode             string
}
type container struct {
	ID, Name, Image string
	Config          struct {
		Labels          map[string]string
		Entrypoint, Cmd []string
		User            string
	}
	HostConfig constraints
	Mounts     []struct {
		Type, Name, Destination string
		RW                      bool
	}
	State struct {
		Running bool
		Health  struct{ Status string }
	}
}

type template struct {
	Image, Network, Hash string
	TUN, SSH, Forward    bool
}

// A nonce distinguishes an interrupted create from a later attempt with the
// same user-facing ID. A volume nonce survives container replacements.
type record struct {
	Installation, Worker, Volume, Nonce, Container string
	VolumeReady                                    bool
	Template                                       template
}

func (r record) name() string   { return "cti-" + r.Nonce }
func (r record) volume() string { return "cti-state-" + r.Volume }
func (r record) labels() map[string]string {
	return map[string]string{"cti.installation": r.Installation, "cti.worker": r.Worker, "cti.volume": r.Volume}
}
func (r record) limits() constraints {
	c := constraints{
		NetworkMode: r.Template.Network, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"},
		ReadonlyRootfs: true, Memory: 512 << 20, NanoCpus: 1_000_000_000, PidsLimit: 128, IpcMode: "private",
		Mounts: []mount{{"volume", r.volume(), "/state"}},
		Tmpfs:  map[string]string{"/run": "nosuid,nodev,noexec,mode=755,size=16m", "/tmp": "nosuid,nodev,noexec,mode=1777,size=32m"},
	}
	if r.Template.TUN {
		c.Devices = []device{{"/dev/net/tun", "/dev/net/tun", "rw"}}
		c.CapAdd = append(c.CapAdd, "NET_ADMIN", "NET_RAW")
	}
	if r.Template.Forward {
		c.Sysctls = map[string]string{"net.ipv4.ip_forward": "1", "net.ipv6.conf.all.forwarding": "1"}
	}
	if r.Template.SSH {
		c.CapAdd = append(c.CapAdd, "SETUID", "SETGID", "CHOWN", "FOWNER", "DAC_OVERRIDE")
		c.Tmpfs["/home/cti"] = "nosuid,nodev,uid=1000,gid=1000,mode=700,size=32m"
	}
	return c
}

func (r record) spec() map[string]any {
	labels := r.labels()
	labels["cti.nonce"] = r.Nonce
	return map[string]any{
		"Image": r.Template.Image, "Entrypoint": []string{"/worker"}, "User": "0:0", "Labels": labels,
		"HostConfig":  r.limits(),
		"Healthcheck": map[string]any{"Test": []string{"CMD", "/worker", "health"}, "Interval": 3_000_000_000, "Timeout": 2_000_000_000, "Retries": 2, "StartPeriod": 45_000_000_000},
	}
}

func matches(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func capsMatch(have, want []string) bool {
	if len(have) != len(want) {
		return false
	}
	for _, cap := range want {
		if !slices.Contains(have, cap) && !slices.Contains(have, "CAP_"+cap) {
			return false
		}
	}
	return true
}

func (r record) owns(c container) bool {
	h, w := c.HostConfig, r.limits()
	if !containerID.MatchString(c.ID) || r.Container != "" && c.ID != r.Container || c.Name != "/"+r.name() || c.Image != r.Template.Image ||
		!matches(c.Config.Labels, r.labels()) || c.Config.Labels["cti.nonce"] != r.Nonce ||
		!slices.Equal(c.Config.Entrypoint, []string{"/worker"}) || len(c.Config.Cmd) != 0 || c.Config.User != "0:0" ||
		h.Privileged || !h.ReadonlyRootfs || h.NetworkMode != w.NetworkMode || h.PidMode != "" || h.IpcMode != w.IpcMode ||
		len(h.Binds) > 0 || len(h.VolumesFrom) > 0 || !capsMatch(h.CapAdd, w.CapAdd) || !capsMatch(h.CapDrop, w.CapDrop) ||
		!slices.Equal(h.Devices, w.Devices) || !slices.Equal(h.Mounts, w.Mounts) || !slices.Equal(h.SecurityOpt, w.SecurityOpt) ||
		h.Memory != w.Memory || h.NanoCpus != w.NanoCpus || h.PidsLimit != w.PidsLimit ||
		!matches(h.Tmpfs, w.Tmpfs) || len(h.Tmpfs) != len(w.Tmpfs) || !matches(h.Sysctls, w.Sysctls) {
		return false
	}
	found := false
	for _, m := range c.Mounts {
		if m.Type == "tmpfs" && w.Tmpfs[m.Destination] != "" {
			continue
		}
		if found || m.Type != "volume" || m.Name != r.volume() || m.Destination != "/state" || !m.RW {
			return false
		}
		found = true
	}
	return found
}

func (e engine) volume(ctx context.Context, r record, create bool) error {
	var v struct {
		Name, Driver    string
		Labels, Options map[string]string
	}
	err := e.call(ctx, "GET", "/volumes/"+r.volume(), nil, &v)
	if errors.Is(err, errMissing) && create {
		err = e.call(ctx, "POST", "/volumes/create", map[string]any{"Name": r.volume(), "Driver": "local", "Labels": r.labels()}, &v)
	}
	if err != nil {
		return err
	}
	if v.Name != r.volume() || v.Driver != "local" || len(v.Options) > 0 || !matches(v.Labels, r.labels()) {
		return errOwnership
	}
	return nil
}

func (e engine) inspect(ctx context.Context, r record) (container, error) {
	var c container
	ref := r.Container
	if ref == "" {
		ref = r.name()
	}
	err := e.call(ctx, "GET", "/containers/"+ref+"/json", nil, &c)
	if err == nil && !r.owns(c) {
		return c, errOwnership
	}
	return c, err
}

// Send the bootstrap secret through Docker's archive stream. It never appears
// in the container configuration, process arguments, logs or ownership record.
type Launch struct {
	Settings
	ControlURL string
}

func (e engine) bootstrap(ctx context.Context, r record, launch Launch) error {
	b, err := json.Marshal(launch)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err = tw.WriteHeader(&tar.Header{Name: "launch.json", Mode: 0600, Size: int64(len(b))}); err != nil {
		return err
	}
	if _, err = tw.Write(b); err != nil {
		return err
	}
	if err = tw.Close(); err != nil {
		return err
	}
	return e.call(ctx, "PUT", "/containers/"+r.Container+"/archive?path="+url.QueryEscape("/state"), &buf, nil)
}
