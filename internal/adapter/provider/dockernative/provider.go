// Package dockernative runs offline sandboxes directly on a local Docker Engine.
package dockernative

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/guestcmd"
	"github.com/luminyra/atoll/internal/adapter/provider/islecompat"
	"github.com/luminyra/isle"
)

// Config identifies the local daemon and the installation owning its sandboxes.
// Pids defaults to 1024. OutputBytes bounds each background command's output.
type Config struct {
	Socket, Owner string
	Pids          int
	OutputBytes   int64
}

// Provider manages offline sandboxes on one local Docker Engine.
type Provider struct {
	c Config
	*guestcmd.Commands
	engine
}

// New configures a provider without contacting Docker.
func New(c Config) (*Provider, error) {
	if c.Socket == "" {
		c.Socket = "/var/run/docker.sock"
	}
	if c.Pids == 0 {
		c.Pids = 1024
	}
	if c.OutputBytes == 0 {
		c.OutputBytes = 64 << 20
	}
	if c.OutputBytes < 0 || c.OutputBytes == math.MaxInt64 {
		return nil, isle.ErrInvalid
	}
	if !isle.ValidID(c.Owner) || c.Pids < 1 || !filepath.IsAbs(c.Socket) || strings.ContainsRune(c.Socket, 0) {
		return nil, isle.ErrInvalid
	}
	p := &Provider{c: c, engine: newEngine(c.Socket)}
	p.Commands = guestcmd.New(p.run, p.detach, c.OutputBytes)
	return p, nil
}

// The Docker administrator controls these labels and names. The sandbox gets
// no socket, host mounts or privileged helper and cannot edit this metadata.
const (
	roleLabel       = "io.luminyra.atoll.provider"
	role            = "docker-native"
	creationTimeout = 30 * time.Second
)

// Capabilities reports the supported subset of the Isle interface.
func (p *Provider) Capabilities(context.Context) (isle.Capabilities, error) {
	// AutoDelete is serviced by Atoll's periodic Reap, also after a restart.
	return isle.Capabilities{Isolation: "container", Network: "none", Commands: true, AutoDelete: true, Background: true, Files: true, Extend: true, Egress: true}, nil
}

// BackendID separates these resources from OpenSandbox and other owners.
func (p *Provider) BackendID() string { return "docker-native:" + p.c.Socket + "#" + p.c.Owner }

// Version binds a stored verification to the Docker and isolation settings.
func (p *Provider) Version(ctx context.Context) (string, error) {
	var v struct{ Version string }
	if err := p.call(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return "", err
	}
	if v.Version == "" {
		return "", isle.ErrUnknown
	}
	// Increment this version when the isolation settings or the verifier's contract change.
	return fmt.Sprintf("docker-native/1 docker/%s pids/%d", v.Version, p.c.Pids), nil
}

type container struct {
	ID, Name   string
	Created    time.Time
	Config     struct{ Labels map[string]string }
	State      struct{ Status string }
	HostConfig struct {
		NetworkMode string
		NanoCPUs    int64
	}
	NetworkSettings struct{ Networks map[string]any }
}

func (c container) offline() bool {
	_, ok := c.NetworkSettings.Networks["none"]
	return c.HostConfig.NetworkMode == "none" && ok && len(c.NetworkSettings.Networks) == 1
}

func (p *Provider) lookup(ctx context.Context, id string) (container, error) {
	if !containerID.MatchString(id) {
		return container{}, isle.ErrInvalid
	}
	var c container
	if err := p.call(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &c); err != nil {
		return container{}, err
	}
	if c.ID != id {
		return container{}, isle.ErrUnknown
	}
	if c.Config.Labels[isle.OwnerLabel] != p.c.Owner || c.Config.Labels[roleLabel] != role || !isle.ValidID(c.Config.Labels[isle.RequestLabel]) {
		return container{}, isle.ErrMissing
	}
	if c.Name != "/"+p.claimName(c.Config.Labels[isle.RequestLabel]) {
		if _, err := leaseTime(c); err != nil {
			return container{}, isle.ErrMissing
		}
	}
	return c, nil
}

// owned checks the immutable identity, owner and isolation before any command
// or file access. Lifecycle cleanup uses lookup even when isolation failed.
func (p *Provider) owned(ctx context.Context, id string) (container, error) {
	c, err := p.lookup(ctx, id)
	if err != nil {
		return container{}, err
	}
	if !c.offline() {
		return container{}, isle.ErrUnenforced
	}
	until, err := leaseTime(c)
	if err != nil {
		return container{}, err
	}
	if !until.After(time.Now()) {
		return container{}, fmt.Errorf("%w: the sandbox lease expired", isle.ErrDenied)
	}
	return c, nil
}

func (p *Provider) CheckEgress(ctx context.Context, id string, e isle.Egress) error {
	if e.Public || len(e.Allow) > 0 {
		return fmt.Errorf("%w: %w", isle.ErrUnenforced, isle.ErrUnsupported)
	}
	if _, err := p.owned(ctx, id); err != nil {
		return fmt.Errorf("%w: %w", isle.ErrUnenforced, err)
	}
	return nil
}

func (p *Provider) image(ctx context.Context, ref string) (string, error) {
	var i struct {
		ID     string
		Config struct{ Volumes map[string]any }
	}
	inspect := func() error { return p.call(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, &i) }
	err := inspect()
	if errors.Is(err, isle.ErrMissing) {
		if err = p.pull(ctx, ref); err == nil {
			err = inspect()
		}
	}
	if err != nil {
		return "", err
	}
	// A declared image volume would add unbounded writable storage outside the
	// memory cgroup. Use the inspected ID so a retag cannot bypass this check.
	if len(i.Config.Volumes) > 0 {
		return "", fmt.Errorf("%w: native images cannot declare volumes", isle.ErrUnsupported)
	}
	if !strings.HasPrefix(i.ID, "sha256:") || !containerID.MatchString(strings.TrimPrefix(i.ID, "sha256:")) {
		return "", isle.ErrUnknown
	}
	return i.ID, nil
}

func (p *Provider) claimName(request string) string {
	sum := sha256.Sum256([]byte(p.c.Owner + "\n" + request))
	return "atoll-native-claim-" + hex.EncodeToString(sum[:16])
}
func leaseName(id string, deadline time.Time) string {
	return "atoll-native-" + id + "-" + strconv.FormatInt(deadline.UnixNano(), 10)
}

// Create starts one workload container from the inspected image ID.
func (p *Provider) Create(ctx context.Context, s isle.Spec) (isle.Instance, error) {
	var zero isle.Instance
	caps, _ := p.Capabilities(ctx)
	if err := islecompat.Validate(s, caps); err != nil {
		return zero, err
	}
	if s.Egress == nil || s.Egress.Public || len(s.Egress.Allow) > 0 {
		return zero, fmt.Errorf("%w: native Docker only supports offline sandboxes", isle.ErrUnsupported)
	}
	if s.DiskMiB > 0 {
		return zero, fmt.Errorf("%w: native Docker has no writable disk quota", isle.ErrUnsupported)
	}
	if int64(s.CPU) > math.MaxInt64/1_000_000_000 || int64(s.MemoryMiB) > math.MaxInt64>>20 || s.Expires.UnixNano() <= 0 {
		return zero, isle.ErrInvalid
	}
	image, err := p.image(ctx, s.Image)
	if err != nil {
		return zero, err
	}
	making, cancel := context.WithTimeout(ctx, creationTimeout)
	defer cancel()
	mem := int64(s.MemoryMiB) << 20
	type obj = map[string]any
	env := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	tmpfs := fmt.Sprintf("rw,nosuid,nodev,size=%d,mode=1777", mem/2)
	cfg := obj{
		"Image": image, "User": "65534:65534", "WorkingDir": "/work", "Env": env,
		"Entrypoint": []string{"/bin/sh", "-c"}, "Cmd": []string{"while :; do sleep 3600; done"},
		"Healthcheck": obj{"Test": []string{"NONE"}},
		"Labels": map[string]string{
			isle.OwnerLabel: p.c.Owner, isle.RequestLabel: s.Request, isle.TemplateLabel: s.Template, roleLabel: role,
		},
		"HostConfig": obj{
			"NetworkMode": "none", "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true, "Tmpfs": map[string]string{"/work": tmpfs, "/tmp": tmpfs},
			"Memory": mem, "MemorySwap": mem, "NanoCPUs": int64(s.CPU) * 1e9, "PidsLimit": p.c.Pids,
			"Init": true, "LogConfig": obj{"Type": "none"},
		},
	}
	var made struct {
		ID       string
		Warnings []string
	}
	err = p.call(making, http.MethodPost, "/containers/create", url.Values{"name": {p.claimName(s.Request)}}, cfg, &made)
	if err != nil {
		return zero, err
	}
	if !containerID.MatchString(made.ID) {
		return zero, isle.ErrUnknown
	}
	// The deterministic name serializes contenders until the permanent lease
	// name is installed. Recheck after taking it in case the lease already exists.
	if len(made.Warnings) > 0 {
		// Docker can accept limits it cannot enforce and report the downgrade
		// only as a warning. Do not start an unverified configuration.
		err = fmt.Errorf("%w: Docker reported a container creation warning: %s", isle.ErrUnsupported, strings.Join(made.Warnings, ", "))
	} else {
		var ids []string
		ids, err = p.list(making, s.Request)
		if err == nil && !slices.Contains(ids, made.ID) {
			err = isle.ErrUnknown
		}
		if err == nil && len(ids) != 1 {
			err = fmt.Errorf("%w: the request already has a sandbox", isle.ErrUnknown)
		}
	}
	if err == nil {
		err = p.rename(making, made.ID, leaseName(made.ID, s.Expires))
	}
	if err == nil {
		err = p.call(making, http.MethodPost, "/containers/"+made.ID+"/start", nil, nil, nil)
	}
	if err == nil {
		var c container
		c, err = p.owned(making, made.ID)
		if err == nil {
			return c.instance(), nil
		}
	}
	clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	// Only the immutable ID returned by our create may be rolled back.
	if rm := p.Delete(clean, made.ID); rm != nil && !errors.Is(rm, isle.ErrMissing) {
		return zero, fmt.Errorf("%w: create failed (%v); rollback unconfirmed: %v", isle.ErrUnknown, err, rm)
	}
	// A label or name mismatch is not proof of absence. Ask the daemon
	// directly by the immutable ID and require its own 404.
	if check := p.call(clean, http.MethodGet, "/containers/"+made.ID+"/json", nil, nil, nil); !errors.Is(check, isle.ErrMissing) {
		return zero, fmt.Errorf("%w: create failed (%v); container absence unconfirmed after rollback", isle.ErrUnknown, err)
	}
	return zero, err
}

func (c container) instance() isle.Instance {
	state := isle.StateFailed
	switch c.State.Status {
	case "running":
		if c.offline() {
			state = isle.StateRunning
		}
	case "created", "restarting":
		if time.Since(c.Created) < 2*creationTimeout {
			state = isle.StatePending
		}
	case "paused":
		state = isle.StatePaused
	case "exited":
		state = isle.StateStopped
	case "removing":
		state = isle.StateTerminated
	}
	return isle.Instance{ID: c.ID, Request: c.Config.Labels[isle.RequestLabel], State: state}
}

func (p *Provider) Get(ctx context.Context, id string) (isle.Instance, error) {
	c, err := p.lookup(ctx, id)
	if err != nil {
		return isle.Instance{}, err
	}
	return c.instance(), nil
}
func (p *Provider) Delete(ctx context.Context, id string) error {
	c, err := p.lookup(ctx, id)
	if err != nil {
		return err
	}
	return p.remove(ctx, c.ID)
}
func (p *Provider) remove(ctx context.Context, ref string) error {
	return p.call(ctx, http.MethodDelete, "/containers/"+ref, url.Values{"force": {"1"}, "v": {"1"}}, nil, nil)
}
func (p *Provider) rename(ctx context.Context, from, to string) error {
	return p.call(ctx, http.MethodPost, "/containers/"+from+"/rename", url.Values{"name": {to}}, nil, nil)
}
