package dockernative

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

// daemonDouble implements just the Engine calls used for lifecycle tests.
// Its state belongs to the socket, independent of each new provider instance.
type daemonDouble struct {
	warnings      []string
	deleteFailure bool
	deleteAckOnly bool
	mu            sync.Mutex
	objects       map[string]container
	serial        int
	config        map[string]any
	volumes       bool
	hasImage      bool
	starts        int
}

func startDaemon(t *testing.T) (Config, *daemonDouble) {
	t.Helper()
	// Darwin limits the absolute Unix socket path to 103 bytes.
	dir, err := os.MkdirTemp("/tmp", "atoll-native-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "engine.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	d := &daemonDouble{objects: make(map[string]container)}
	server := http.Server{Handler: http.HandlerFunc(d.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return Config{Owner: "test-owner", Socket: socket, Pids: 128}, d
}
func (d *daemonDouble) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	write := func(v any) { json.NewEncoder(w).Encode(v) }
	miss := func() { http.Error(w, "missing", 404) }
	path := strings.TrimPrefix(r.URL.Path, api)
	switch {
	case path == "/version":
		write(map[string]string{"Version": "28.0"})
	case r.Method == "GET" && strings.HasPrefix(path, "/images/"):
		if !d.hasImage {
			miss()
			return
		}
		vol := map[string]any{}
		if d.volumes {
			vol["/data"] = struct{}{}
		}
		write(map[string]any{"Id": "sha256:" + strings.Repeat("a", 64), "Config": map[string]any{"Volumes": vol}})
	case path == "/images/create":
		d.hasImage = true
		write(map[string]string{"status": "done"})
	case path == "/containers/create":
		name := "/" + r.URL.Query().Get("name")
		for _, c := range d.objects {
			if c.Name == name {
				http.Error(w, "name taken", 409)
				return
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&d.config); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		d.serial++
		c := container{ID: fmt.Sprintf("%064x", d.serial), Name: name, Created: time.Now()}
		c.Config.Labels = make(map[string]string)
		for k, v := range d.config["Labels"].(map[string]any) {
			c.Config.Labels[k] = v.(string)
		}
		c.State.Status = "created"
		c.HostConfig.NetworkMode = "none"
		c.HostConfig.NanoCPUs = 1e9
		c.NetworkSettings.Networks = map[string]any{"none": struct{}{}}
		d.objects[c.ID] = c
		write(map[string]any{"Id": c.ID, "Warnings": d.warnings})
	case path == "/containers/json":
		var filters map[string][]string
		if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		rows := []map[string]string{}
		for _, c := range d.objects {
			match := true
			for _, s := range filters["label"] {
				k, v, _ := strings.Cut(s, "=")
				if c.Config.Labels[k] != v {
					match = false
				}
			}
			if match {
				rows = append(rows, map[string]string{"Id": c.ID})
			}
		}
		write(rows)
	case strings.HasPrefix(path, "/containers/"):
		ref, action, _ := strings.Cut(strings.TrimPrefix(path, "/containers/"), "/")
		for _, c := range d.objects {
			if ref == strings.TrimPrefix(c.Name, "/") {
				ref = c.ID
				break
			}
		}
		c, ok := d.objects[ref]
		if !ok {
			miss()
			return
		}
		switch {
		case action == "json":
			write(c)
		case action == "start":
			d.starts++
			c.State.Status = "running"
			d.objects[ref] = c
		case action == "rename":
			c.Name = "/" + r.URL.Query().Get("name")
			d.objects[ref] = c
		case action == "stats":
			write(map[string]any{"id": ref, "read": time.Now(), "memory_stats": map[string]int{"usage": 256, "limit": 4096}, "pids_stats": map[string]int{"current": 3}})
		case r.Method == "DELETE":
			if d.deleteFailure {
				http.Error(w, "temporary engine failure", http.StatusServiceUnavailable)
				return
			}
			if !d.deleteAckOnly {
				delete(d.objects, ref)
			}
		default:
			miss()
		}
	default:
		miss()
	}
}

func nativeTestSpec() isle.Spec {
	return isle.Spec{Request: "request", Template: "alpine", Image: "alpine:3", CPU: 1, MemoryMiB: 128, Egress: &isle.Egress{}, Expires: time.Now().Add(time.Minute)}
}

func TestNativeEngineRecoveryAndOwnership(t *testing.T) {
	cfg, d := startDaemon(t)
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	spec := nativeTestSpec()
	spec.Template = "alpine.3.23"
	spec.Env = map[string]string{"B": "2", "A": "1"}
	x, err := p.Create(ctx, spec)
	if err != nil || x.State != isle.StateRunning {
		t.Fatalf("create: %+v %v", x, err)
	}
	d.mu.Lock()
	h := d.config["HostConfig"].(map[string]any)
	cfgOK := d.config["Labels"].(map[string]any)[isle.TemplateLabel] == spec.Template && d.config["WorkingDir"] == "/work" && d.config["User"] == "65534:65534" && h["ReadonlyRootfs"] == true && h["NetworkMode"] == "none" && h["Memory"] == float64(128<<20) && h["MemorySwap"] == h["Memory"] && h["NanoCPUs"] == 1e9 && h["PidsLimit"] == float64(128) && reflect.DeepEqual(h["CapDrop"], []any{"ALL"}) && reflect.DeepEqual(h["SecurityOpt"], []any{"no-new-privileges:true"}) && len(h["Tmpfs"].(map[string]any)) == 2 && reflect.DeepEqual(d.config["Env"], []any{"A=1", "B=2"})
	d.mu.Unlock()
	if !cfgOK {
		t.Fatalf("unexpected create settings: %+v", d.config)
	}
	if _, err = p.Create(ctx, spec); !errors.Is(err, isle.ErrUnknown) {
		t.Fatalf("duplicate request: %v", err)
	}
	d.mu.Lock()
	total, starts := len(d.objects), d.starts
	d.mu.Unlock()
	if total != 1 || starts != 1 {
		t.Fatalf("duplicate changed running containers: %d instances, %d starts", total, starts)
	}
	p, _ = New(cfg)
	got, err := p.FindByRequest(ctx, spec.Request)
	if err != nil || got != x {
		t.Fatalf("find after restart: %+v %v", got, err)
	}
	if v, err := p.Version(ctx); v == "" || err != nil {
		t.Fatalf("version: %q %v", v, err)
	}
	otherCfg := cfg
	otherCfg.Owner = "other"
	other, _ := New(otherCfg)
	if p.BackendID() == other.BackendID() {
		t.Fatal("same backend ID")
	}
	for _, err := range []error{other.Delete(ctx, x.ID), other.Extend(ctx, x.ID, time.Now().Add(time.Hour)), other.CheckEgress(ctx, x.ID, isle.Egress{})} {
		if !errors.Is(err, isle.ErrMissing) {
			t.Fatalf("foreign operation: %v", err)
		}
	}
	if err = other.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if err = p.CheckEgress(ctx, x.ID, isle.Egress{}); err != nil {
		t.Fatal(err)
	}
	stats, err := p.Stats(ctx, x.ID)
	if err != nil || stats.MemoryLimit != 4096 || stats.PIDs != 3 || stats.CPULimit != 1 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
	old := leaseName(x.ID, spec.Expires)
	until := time.Now().Add(time.Hour)
	if err = p.Extend(ctx, x.ID, until); err != nil {
		t.Fatal(err)
	}
	p, _ = New(cfg)
	c, err := p.lookup(ctx, x.ID)
	if err != nil || c.Name != "/"+leaseName(x.ID, until) {
		t.Fatalf("renewal not persisted: %+v %v", c, err)
	}
	if err = p.remove(ctx, old); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("stale expiry touched renewed sandbox: %v", err)
	}
	d.mu.Lock()
	c.NetworkSettings.Networks["bridge"] = struct{}{}
	d.objects[x.ID] = c
	d.mu.Unlock()
	if err = p.CheckEgress(ctx, x.ID, isle.Egress{}); !errors.Is(err, isle.ErrUnenforced) {
		t.Fatalf("additional network allowed: %v", err)
	}
	if err = p.Delete(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = p.FindByRequest(ctx, spec.Request); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("deleted lease found: %v", err)
	}
}

func TestNativeDoesNotStartOnEngineWarning(t *testing.T) {
	cfg, d := startDaemon(t)
	d.mu.Lock()
	d.warnings = []string{"No memory limit support"}
	d.mu.Unlock()
	p, _ := New(cfg)
	if _, err := p.Create(t.Context(), nativeTestSpec()); !errors.Is(err, isle.ErrUnsupported) {
		t.Fatalf("downgraded container allowed: %v", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.starts != 0 || len(d.objects) != 0 {
		t.Fatal("the downgraded container was started or left behind")
	}
}

func TestNativeReap(t *testing.T) {
	cfg, d := startDaemon(t)
	p, _ := New(cfg)
	ctx := t.Context()
	x, err := p.Create(ctx, nativeTestSpec())
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := p.lookup(ctx, x.ID)
	if err != nil {
		t.Fatalf("fresh lease removed: %v", err)
	}
	c.Name = "/" + leaseName(x.ID, time.Now().Add(-time.Second))
	d.mu.Lock()
	d.objects[x.ID] = c
	d.mu.Unlock()
	p, _ = New(cfg)
	if err = p.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Get(ctx, x.ID); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("expired lease remains: %v", err)
	}
}

func TestNativeDottedNames(t *testing.T) {
	p, _ := New(Config{Owner: "test", Socket: "/no/docker.sock"})
	s := nativeTestSpec()
	s.Template = ".bad"
	if _, err := p.Create(t.Context(), s); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("invalid dotted template: %v", err)
	}
	s.Template = "alpine.3"
	s.Request = "invalid.request"
	if _, err := p.Create(t.Context(), s); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("dotted request accepted: %v", err)
	}
}

func TestNativeRejectsUnsupportedPoliciesBeforeDocker(t *testing.T) {
	p, _ := New(Config{Owner: "test", Socket: "/no/docker.sock"})
	for _, modify := range []func(*isle.Spec){func(s *isle.Spec) { s.Egress = nil }, func(s *isle.Spec) { s.Egress.Public = true }, func(s *isle.Spec) { s.Egress.Allow = []string{"example.com"} }, func(s *isle.Spec) { s.DiskMiB = 32 }, func(s *isle.Spec) { s.Require.Ports = true }, func(s *isle.Spec) { s.Require.Credentials = true }} {
		s := nativeTestSpec()
		modify(&s)
		if _, err := p.Create(t.Context(), s); !errors.Is(err, isle.ErrUnsupported) {
			t.Fatalf("unsupported specification: %v", err)
		}
	}
	if _, err := p.owned(t.Context(), "../../containers/json"); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("invalid container ID: %v", err)
	}
	if err := p.CheckEgress(t.Context(), strings.Repeat("a", 64), isle.Egress{}); !errors.Is(err, isle.ErrUnenforced) {
		t.Fatalf("offline Docker: %v", err)
	}
	cfg, d := startDaemon(t)
	d.mu.Lock()
	d.volumes = true
	d.mu.Unlock()
	p, _ = New(cfg)
	if _, err := p.Create(t.Context(), nativeTestSpec()); !errors.Is(err, isle.ErrUnsupported) {
		t.Fatalf("anonymous volume allowed: %v", err)
	}
}

func TestRollbackMustConfirmRemoval(t *testing.T) {
	for _, ack := range []bool{false, true} {
		t.Run(fmt.Sprint("deleteAcknowledged=", ack), func(t *testing.T) {
			cfg, d := startDaemon(t)
			d.mu.Lock()
			d.warnings = []string{"resource control unavailable"}
			d.deleteFailure = !ack
			d.deleteAckOnly = ack
			d.mu.Unlock()
			p, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			s := nativeTestSpec()
			_, err = p.Create(t.Context(), s)
			if !errors.Is(err, isle.ErrUnknown) || errors.Is(err, isle.ErrUnsupported) {
				t.Fatalf("rollback outcome %v", err)
			}
			x, err := p.FindByRequest(t.Context(), s.Request)
			if err != nil || x.ID == "" {
				t.Fatalf("lost unconfirmed allocation: %+v %v", x, err)
			}
			d.mu.Lock()
			d.deleteFailure = false
			d.deleteAckOnly = false
			d.mu.Unlock()
			if err = p.Delete(t.Context(), x.ID); err != nil {
				t.Fatal(err)
			}
			if _, err = p.FindByRequest(t.Context(), s.Request); !errors.Is(err, isle.ErrMissing) {
				t.Fatal(err)
			}
		})
	}
}
