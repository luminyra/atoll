package cubesandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

const image = "alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// cubeAPI speaks the public E2B routes. The traffic token is deliberately
// present only in the POST response, as it is in CubeAPI's real GET/CONNECT.
type cubeAPI struct {
	mu                                             sync.Mutex
	boxes                                          map[string]sandboxInfo
	posts, deletes, extensions                     int
	modify                                         func(*sandboxInfo)
	deleteDenied, delayedDelete                    bool
	corruptResponse, duplicate, loop, missingToken bool
}

func (a *cubeAPI) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer private-api" {
		t.Error("control credential missing")
		w.WriteHeader(401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	switch {
	case r.Method == "GET" && r.URL.Path == "/health":
		_ = enc.Encode(map[string]string{"status": "ok"})
	case r.Method == "GET" && r.URL.Path == "/v2/sandboxes":
		q := r.URL.Query()
		filter, _ := url.ParseQuery(q.Get("metadata"))
		if filter.Get(isle.OwnerLabel) != "test" || !strings.Contains(q.Get("state"), "unknown") {
			t.Error("incomplete lookup", q)
		}
		if a.loop || q.Get("nextToken") == "" {
			w.Header().Set("X-Next-Token", "page2")
			_ = enc.Encode([]sandboxInfo{})
			return
		}
		out := []sandboxInfo{}
		for _, b := range a.boxes {
			if f := filter.Get(isle.RequestLabel); f == "" || f == b.Metadata[isle.RequestLabel] {
				out = append(out, b)
			}
		}
		if a.duplicate && len(out) > 0 {
			out = append(out, out[0])
		}
		_ = enc.Encode(out)
	case r.Method == "POST" && r.URL.Path == "/sandboxes":
		var in struct {
			TemplateID        string
			EnvVars, Metadata map[string]string
			Timeout           int
			CPUCount          int   `json:"cpuCount"`
			MemoryMB          int   `json:"memoryMB"`
			Internet          *bool `json:"allow_internet_access"`
			Network           struct {
				AllowPublicTraffic *bool
				DenyOut            []string
			}
			Lifecycle struct {
				OnTimeout  string
				AutoResume bool
			}
			RestartPolicy string
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Internet == nil || *in.Internet || in.Network.AllowPublicTraffic == nil || *in.Network.AllowPublicTraffic || len(in.Network.DenyOut) != 1 || in.Network.DenyOut[0] != "0.0.0.0/0" || in.Lifecycle.OnTimeout != "kill" || in.Lifecycle.AutoResume || in.Timeout < 1 || in.TemplateID != "tpl42" || in.EnvVars["LANG"] != "C" || in.RestartPolicy != "Never" {
			t.Error("incorrect Cube create body", in)
		}
		a.posts++
		id := "sb-" + strconv.Itoa(a.posts)
		milli := in.CPUCount * 1000
		b := sandboxInfo{SandboxID: id, TemplateID: in.TemplateID, State: "running", CPUCount: in.CPUCount, CPUMilli: &milli, MemoryMB: in.MemoryMB, Metadata: in.Metadata, AllowInternetAccess: in.Internet}
		b.Lifecycle = &in.Lifecycle
		b.Network = &struct {
			AllowPublicTraffic *bool
			AllowOut, DenyOut  []string
			RulesPresent       bool
		}{AllowPublicTraffic: in.Network.AllowPublicTraffic, DenyOut: in.Network.DenyOut}
		if a.modify != nil {
			a.modify(&b)
		}
		a.boxes[id] = b
		w.WriteHeader(201)
		if a.corruptResponse {
			_, _ = w.Write([]byte("{"))
			return
		}
		token := "secret-traffic"
		if a.missingToken {
			token = ""
		}
		_ = enc.Encode(map[string]string{"sandboxID": id, "templateID": in.TemplateID, "trafficAccessToken": token, "domain": "untrusted.invalid"})
	default:
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 2 || parts[0] != "sandboxes" {
			t.Error("unknown path", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		id := parts[1]
		b, ok := a.boxes[id]
		if !ok {
			w.WriteHeader(404)
			return
		}
		switch {
		case r.Method == "GET" && len(parts) == 2:
			_ = enc.Encode(b)
		case r.Method == "DELETE" && len(parts) == 2:
			if a.deleteDenied {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if !a.delayedDelete {
				delete(a.boxes, id)
			}
			a.deletes++
			w.WriteHeader(204)
		case r.Method == "POST" && len(parts) == 3 && parts[2] == "timeout":
			var x struct{ Timeout int }
			if json.NewDecoder(r.Body).Decode(&x) != nil || x.Timeout < 1 {
				t.Error("wrong timeout")
			}
			a.extensions++
			w.WriteHeader(204)
		case r.Method == "GET" && len(parts) == 4 && parts[2] == "exposed-ports" && parts[3] == "39981":
			_ = enc.Encode(map[string]any{"sandboxID": id, "containerPort": 39981, "mode": "host_port", "endpoint": "10.0.0.10:42123", "hostIP": "10.0.0.10", "hostPort": 42123})
		default:
			t.Error("unexpected route", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}
}
func cubeFixture(t *testing.T) (*Provider, *cubeAPI, isle.Spec) {
	t.Helper()
	a := &cubeAPI{boxes: map[string]sandboxInfo{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serve(t, w, r) }))
	t.Cleanup(srv.Close)
	p, e := New(Config{APIKey: "private-api", Origin: srv.URL, ProxyOrigin: srv.URL, SandboxDomain: "sandbox.test", Owner: "test", Revision: "v-test", StateDir: t.TempDir(), Templates: map[string]string{image: "tpl42"}})
	if e != nil {
		t.Fatal(e)
	}
	return p, a, isle.Spec{Request: "atoll-probe-request", Template: "shell.1", Image: image, CPU: 1, MemoryMiB: 256, Env: map[string]string{"LANG": "C"}, Expires: time.Now().Add(time.Minute), Egress: &isle.Egress{}}
}
func TestCubeLifecycleRecovery(t *testing.T) {
	p, a, s := cubeFixture(t)
	ctx := t.Context()
	v, e := p.Version(ctx)
	if e != nil || !strings.HasPrefix(v, "cube/2/") {
		t.Fatal(v, e)
	}
	x, e := p.Create(ctx, s)
	if e != nil || x.State != isle.StateRunning || x.Request != s.Request {
		t.Fatal(x, e)
	}
	if _, e = p.Create(ctx, s); !errors.Is(e, isle.ErrUnknown) || a.posts != 1 {
		t.Fatalf("duplicate %v, calls %d", e, a.posts)
	}
	st, e := os.Stat(filepath.Join(p.stateDir, x.ID+".json"))
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, e)
	}
	again, e := New(p.c)
	if e != nil {
		t.Fatal(e)
	}
	y, e := again.FindByRequest(ctx, s.Request)
	if e != nil || x != y {
		t.Fatal(y, e)
	}
	req, e := again.guestRequest(ctx, x.ID, "GET", "/files", url.Values{"path": {"/work/a"}}, nil)
	if e != nil || req.URL.Host != strings.TrimPrefix(p.c.ProxyOrigin, "http://") || req.Host != "49983-"+x.ID+".sandbox.test" || req.Header.Get("cube-traffic-access-token") != "secret-traffic" || req.Header.Get("Authorization") != "" {
		t.Fatalf("untrusted routing or missing token, err %v", e)
	}
	ep, e := again.MicroVMProbeEndpoint(ctx, x.ID)
	if e != nil || ep.String() != "10.0.0.10:42123" {
		t.Fatal(ep, e)
	}
	if _, err := again.DialMicroVMProbe(ctx, x.ID, netip.AddrPortFrom(ep.Addr(), ep.Port()+1)); err == nil || !strings.Contains(err.Error(), "mapping changed") {
		t.Fatal("unexpectedly followed a changed host port", err)
	}
	until := s.Expires.Add(time.Hour)
	if e = again.Extend(ctx, x.ID, until); e != nil || a.extensions != 1 {
		t.Fatal(e)
	}
	r, e := p.record(x.ID)
	if e != nil || !r.Expires.Equal(until) {
		t.Fatal(e)
	}
	r.Expires = time.Now().Add(-time.Second)
	if e = p.save(r); e != nil {
		t.Fatal(e)
	}
	if _, e = p.guestRequest(ctx, x.ID, "GET", "/files", nil, nil); !errors.Is(e, isle.ErrDenied) {
		t.Fatal(e)
	}
	if e = again.Reap(ctx); e != nil || a.deletes != 1 {
		t.Fatal(e)
	}
	if _, e = p.FindByRequest(ctx, s.Request); !errors.Is(e, isle.ErrMissing) {
		t.Fatal(e)
	}
}
func TestCubePolicyReadbackRollback(t *testing.T) {
	for name, change := range map[string]func(*sandboxInfo){"unreported policy": func(b *sandboxInfo) { b.AllowInternetAccess = nil }, "open domain": func(b *sandboxInfo) { b.Network.AllowOut = []string{"example.test"} }, "secret rules": func(b *sandboxInfo) { b.Network.RulesPresent = true }, "different size": func(b *sandboxInfo) { b.MemoryMB = 512 }, "different template": func(b *sandboxInfo) { b.TemplateID = "other" }, "auto resume": func(b *sandboxInfo) { b.Lifecycle.AutoResume = true }, "no private token": nil} {
		t.Run(name, func(t *testing.T) {
			p, a, s := cubeFixture(t)
			a.modify = change
			a.missingToken = change == nil
			if _, e := p.Create(t.Context(), s); !errors.Is(e, isle.ErrUnenforced) || a.deletes != 1 {
				t.Fatalf("invalid sandbox retained: %v, deletes %d", e, a.deletes)
			}
		})
	}
}
func TestCubeUnconfirmedCreateAndOwnership(t *testing.T) {
	p, a, s := cubeFixture(t)
	ctx := t.Context()
	a.corruptResponse = true
	if _, e := p.Create(ctx, s); !errors.Is(e, isle.ErrUnknown) {
		t.Fatal(e)
	}
	x, e := p.FindByRequest(ctx, s.Request)
	if e != nil || x.State != isle.StateFailed {
		t.Fatal(x, e)
	}
	if _, e := p.guestRequest(ctx, x.ID, "GET", "/files", nil, nil); e == nil {
		t.Fatal("lost token granted access")
	}
	a.duplicate = true
	if _, e := p.FindByRequest(ctx, s.Request); !errors.Is(e, isle.ErrUnknown) {
		t.Fatal(e)
	}
	a.duplicate = false
	a.loop = true
	if _, e := p.FindByRequest(ctx, s.Request); !errors.Is(e, isle.ErrUnknown) {
		t.Fatal(e)
	}
	a.loop = false
	a.mu.Lock()
	b := a.boxes[x.ID]
	b.Metadata[isle.OwnerLabel] = "other"
	a.mu.Unlock()
	if e = p.Delete(ctx, x.ID); !errors.Is(e, isle.ErrMissing) || a.deletes != 0 {
		t.Fatal(e, a.deletes)
	}
	if _, e = p.Get(ctx, x.ID); !errors.Is(e, isle.ErrMissing) {
		t.Fatal(e)
	}
}
func TestCubeRejectsUnsupportedBeforeCreate(t *testing.T) {
	p, a, s := cubeFixture(t)
	ctx := context.Background()
	for _, change := range []func(*isle.Spec){func(v *isle.Spec) { v.Egress = nil }, func(v *isle.Spec) { v.Egress = &isle.Egress{Public: true} }, func(v *isle.Spec) { v.DiskMiB = 64 }, func(v *isle.Spec) { v.Image = "other" }} {
		v := s
		change(&v)
		if _, err := p.Create(ctx, v); err == nil || a.posts != 0 {
			t.Fatal(err)
		}
	}
	for _, change := range []func(*Config){func(c *Config) { c.Origin = "http://example.com" }, func(c *Config) { c.ProxyOrigin = "https://u:p@example.com" }, func(c *Config) { c.SandboxDomain = "example.com/path" }, func(c *Config) { c.APIKey = "" }, func(c *Config) { c.Revision = "" }, func(c *Config) { c.StateDir = "relative" }, func(c *Config) { c.Templates = map[string]string{"alpine:latest": "tpl"} }} {
		v := p.c
		change(&v)
		if e := v.Validate(); e == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}

func TestCubePendingCreateSurvivesRestartAndVisibilityLag(t *testing.T) {
	p, a, s := cubeFixture(t)
	a.corruptResponse = true
	ctx := t.Context()
	if _, err := p.Create(ctx, s); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	// The scheduler has not published the allocation yet. A fresh process
	// with only persisted state must neither claim absence nor issue a POST.
	a.mu.Lock()
	clear(a.boxes)
	a.mu.Unlock()
	q, err := New(p.c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = q.FindByRequest(ctx, s.Request); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err = q.Create(ctx, s); !errors.Is(err, isle.ErrUnknown) || a.posts != 1 {
		t.Fatal(err, a.posts)
	}
	if err = q.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(q.pendingPath(s.Request)); err != nil {
		t.Fatal("reap removed a pending request before expiry", err)
	}
}

func TestCubeRequestsActualResources(t *testing.T) {
	p, a, s := cubeFixture(t)
	s.CPU, s.MemoryMiB = 2, 512
	x, err := p.Create(t.Context(), s)
	if err != nil || x.State != isle.StateRunning || a.deletes != 0 {
		t.Fatalf("non-default shape: instance %v, error %v, deletes %d", x, err, a.deletes)
	}
	b := a.boxes[x.ID]
	if b.CPUCount != 2 || b.CPUMilli == nil || *b.CPUMilli != 2000 || b.MemoryMB != 512 {
		t.Fatalf("unexpected allocation: CPU %d, memory %d", b.CPUCount, b.MemoryMB)
	}
	if err := p.ValidateTemplate(image, 2147484, 512); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal("accepted CPU outside Cube readback range", err)
	}
	// Alignment depends on the template's boot memory, which is held by Cube.
	if err := p.ValidateTemplate(image, 1, 257); err != nil {
		t.Fatal(err)
	}
}

func TestCubeUnconfirmedRollbackRetainsIntent(t *testing.T) {
	for _, deny := range []bool{true, false} {
		p, a, s := cubeFixture(t)
		a.deleteDenied, a.delayedDelete = deny, !deny
		a.modify = func(b *sandboxInfo) { b.MemoryMB++ }
		_, err := p.Create(t.Context(), s)
		if !errors.Is(err, isle.ErrUnknown) || errors.Is(err, isle.ErrDenied) || errors.Is(err, isle.ErrInvalid) || errors.Is(err, isle.ErrMissing) {
			t.Fatalf("denied=%t: unconfirmed rollback classified as %v", deny, err)
		}
		if _, err := p.readPending(s.Request); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Create(t.Context(), s); !errors.Is(err, isle.ErrUnknown) || a.posts != 1 {
			t.Fatal("replayed ambiguous rollback", err, a.posts)
		}
	}
}

func TestCubePendingPublication(t *testing.T) {
	p, _, s := cubeFixture(t)
	if err := p.ensureDir(); err != nil {
		t.Fatal(err)
	}
	// At publication the staged file must already be complete and the final
	// name must not exist. A publisher failure must leave no partial intent.
	injected := errors.New("publish failed")
	err := p.writePending(s.Request, s.Expires, func(stage, final string) error {
		b, err := os.ReadFile(stage)
		if err != nil || string(b) != strconv.FormatInt(s.Expires.Unix(), 10)+"\n" {
			t.Fatalf("incomplete stage %q: %v", b, err)
		}
		if _, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("premature publication", err)
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	if _, err := p.readPending(s.Request); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	type result struct {
		deadline time.Time
		err      error
	}
	const writers = 8
	results := make(chan result, writers)
	for i := 0; i < writers; i++ {
		go func() {
			d := s.Expires.Add(time.Duration(i) * time.Second)
			results <- result{d, p.markPending(s.Request, d)}
		}()
	}
	var winner time.Time
	for range writers {
		r := <-results
		if r.err == nil {
			if !winner.IsZero() {
				t.Fatal("two writers published")
			}
			winner = r.deadline
		} else if !errors.Is(r.err, isle.ErrUnknown) {
			t.Fatal(r.err)
		}
	}
	deadline, err := p.readPending(s.Request)
	if winner.IsZero() || err != nil || deadline.Unix() != winner.Unix() {
		t.Fatal("original intent overwritten", winner, deadline, err)
	}
}

func TestCubeDamagedPendingNeedsEvidence(t *testing.T) {
	p, a, s := cubeFixture(t)
	ctx := t.Context()
	if err := p.ensureDir(); err != nil {
		t.Fatal(err)
	}
	path := p.pendingPath(s.Request)
	old := time.Now().Add(-48 * time.Hour)
	for _, damaged := range []string{"", "173", "garbage\n", "0\n"} {
		if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		if err := p.Reap(ctx); !errors.Is(err, errDamagedPending) || !strings.Contains(err.Error(), s.Request) {
			t.Fatal(err)
		}
		if _, err := p.FindByRequest(ctx, s.Request); !errors.Is(err, errDamagedPending) || !errors.Is(err, isle.ErrUnknown) {
			t.Fatal(err)
		}
		if _, err := p.Create(ctx, s); !errors.Is(err, isle.ErrUnknown) || a.posts != 0 {
			t.Fatal(err, a.posts)
		}
	}
	// Explicit recovery from a verified lease deadline: the first full scan
	// without a matching allocation after expiry + grace clears the intent.
	if err := p.writePending(s.Request, old, os.Rename); err != nil {
		t.Fatal(err)
	}
	if err := p.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.FindByRequest(ctx, s.Request); !errors.Is(err, isle.ErrMissing) {
		t.Fatal(err)
	}
}

func TestCubeRepairsPendingFromUniqueOwnedAllocation(t *testing.T) {
	p, a, s := cubeFixture(t)
	ctx := t.Context()
	a.corruptResponse = true
	if _, err := p.Create(ctx, s); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.pendingPath(s.Request), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a.duplicate = true
	if err := p.Reap(ctx); !errors.Is(err, errDamagedPending) {
		t.Fatal("ambiguous allocation repaired intent", err)
	}
	a.duplicate = false
	if err := p.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := p.readPending(s.Request)
	if err != nil || d.Unix() != s.Expires.Unix() || a.posts != 1 || a.deletes != 0 {
		t.Fatal(d, err, a.posts, a.deletes)
	}
}
