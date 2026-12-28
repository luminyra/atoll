//go:build integration

package atoll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/tide"
	"github.com/luminyra/wake"
	"github.com/luminyra/writ"
)

const digestA, digestB = "alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "alpine@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

var build = Definition{Name: "build", Image: digestA, CPU: 1, MemoryMiB: 256, DefaultTTL: time.Minute, MaxTTL: time.Hour, Allow: []string{"app", "app2"}}

func database(t *testing.T) *cask.DB {
	return casktest.Open(t, "ATOLL_TEST_DATABASE_URL", nil)
}

func open(t *testing.T, db *cask.DB, c Config) *Service {
	t.Helper()
	c.Identity, c.Hosts = cast(), testHosts
	if c.BackendID == "" {
		c.BackendID = "demo"
	}
	s, err := New(t.Context(), db, c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// attest records that a backend's sandboxes are contained.
func attest(t *testing.T, s *Service, version string, network, peers bool) {
	t.Helper()
	attestAll(t, s, version, network, peers, true, true)
}

func attestAll(t *testing.T, s *Service, version string, network, peers, resources, disk bool) {
	t.Helper()
	if _, err := s.db.Pool().Exec(`INSERT INTO verifications(id,backend,backend_version,denied_hash,network,peers,resources,disk,checks,operator) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'[]','test')`,
		uuid.NewV7().String(), s.backend, version, s.deniedHash, network, peers, resources, disk); err != nil {
		t.Fatal(err)
	}
	s.version.Lock()
	s.version.value = ""
	s.version.Unlock()
}

// ready returns a service that admits leases of the template build.
func ready(t *testing.T, p Provider, c Config) *Service {
	t.Helper()
	c.Provider = p
	s := open(t, database(t), c)
	attest(t, s, "1", true, true)
	if n, err := s.Publish(t.Context(), "op", build); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	return s
}

func execute(t *testing.T, s *Service, statement string, args ...any) {
	t.Helper()
	if _, err := s.db.Pool().Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

func sweep(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// begin returns a running lease.
func begin(t *testing.T, s *Service, token, key string) Lease {
	t.Helper()
	l, err := s.Apply(t.Context(), token, key, Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	return state(t, s, token, l.ID, "running")
}

func state(t *testing.T, s *Service, token, id, want string) Lease {
	t.Helper()
	l, err := s.Get(t.Context(), token, id)
	if err != nil || l.State != want {
		t.Fatalf("lease %+v, %v; want %s", l, err, want)
	}
	return l
}

func launch(t *testing.T, s *Service, token, lease, key string) Command {
	t.Helper()
	c, err := s.Start(t.Context(), token, lease, key, Run{Command: "make", TimeoutSeconds: 60})
	if err != nil || c.State != "running" {
		t.Fatalf("command %+v, %v", c, err)
	}
	return c
}

func inspect(t *testing.T, s *Service, token, lease, id, want, reason string) Command {
	t.Helper()
	c, err := s.Command(t.Context(), token, lease, id, 0)
	if err != nil || c.State != want || c.Reason != reason {
		t.Fatalf("command %+v, %v; want %s %q", c, err, want, reason)
	}
	return c
}

func TestListActiveLeases(t *testing.T) {
	s := ready(t, newFake(), Config{})
	l := begin(t, s, "alice", "long-lived")
	execute(t, s, `INSERT INTO leases (id, tenant, actor, request, input_hash, template, version, cpu, memory_mib, disk_mib,
		desired, actual, backend, expires, max_expires, created_at)
		SELECT gen_random_uuid(), tenant, actor, 'ended-' || i, input_hash, template, version, cpu, memory_mib, disk_mib,
			'gone', 'gone', backend, expires, max_expires, created_at + interval '1 second'
		FROM leases CROSS JOIN generate_series(1, 100) i WHERE id=$1`, l.ID)
	recent, err := s.List(t.Context(), "alice")
	if err != nil || len(recent) != maxList || recent[0].State != "ended" {
		t.Fatalf("recent leases: %d, %v", len(recent), err)
	}
	for _, token := range []string{"alice", "bob"} {
		w := answer(s, request("GET /v1/leases?active=true", token, "", ""))
		var body struct {
			Active bool `json:"active_only"`
			Leases []Lease
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || !body.Active {
			t.Fatalf("%s: %d %s", token, w.Code, w.Body)
		}
		if token == "alice" && (len(body.Leases) != 1 || body.Leases[0].ID != l.ID) || token == "bob" && len(body.Leases) != 0 {
			t.Fatalf("%s: unexpected leases: %+v", token, body.Leases)
		}
	}
}

// TestTenantsApart calls every endpoint for alice's lease and command as
// everybody else. The answers must be those for a lease that does not exist,
// and nothing may change.
func TestTenantsApart(t *testing.T) {
	p := newFake()
	s := ready(t, p, Config{})
	l := begin(t, s, "alice", "one")
	other := begin(t, s, "alice", "two")
	c := launch(t, s, "alice", l.ID, "stolen")
	if err := s.Upload(t.Context(), "alice", l.ID, "/work/a", strings.NewReader("secret")); err != nil {
		t.Fatal(err)
	}
	started := p.started
	tried := 0
	for pattern := range s.endpoints() {
		if !strings.Contains(pattern, "{id}") {
			continue
		}
		for _, token := range []string{"bob", "agent", "carol", "dave", "mallory", "moved"} {
			tried++
			w := answer(s, request(pattern, token, l.ID, c.ID))
			nothing := answer(s, request(pattern, token, someLease, someCommand))
			if w.Code != 403 || w.Body.String() != nothing.Body.String() || nothing.Code != 403 {
				t.Errorf("%s as %s: %d %s, for no lease %d %s", pattern, token, w.Code, w.Body, nothing.Code, nothing.Body)
			}
		}
		// A command belongs to its lease, also between leases of one caller.
		if strings.Contains(pattern, "{cid}") {
			if w := answer(s, request(pattern, "alice", other.ID, c.ID)); w.Code != 403 {
				t.Errorf("%s through another lease: %d", pattern, w.Code)
			}
		}
	}
	if tried != 17*6 {
		t.Errorf("tried %d requests", tried)
	}
	for _, token := range []string{"bob", "agent", "carol", "dave", "mallory", "moved"} {
		if list, err := s.List(t.Context(), token); err != nil || len(list) != 0 {
			t.Errorf("%s lists %v, %v", token, list, err)
		}
		// The same idempotency key is another request of another caller.
		if got, err := s.Apply(t.Context(), token, "one", Order{Template: "build"}); err != nil && !errors.Is(err, ErrQuota) || got.ID == l.ID {
			t.Errorf("%s got %+v, %v for alice's key", token, got, err)
		}
	}
	state(t, s, "alice", l.ID, "running")
	inspect(t, s, "alice", l.ID, c.ID, "running", "")
	if box := p.sandboxes["s1"]; string(box.files["/work/a"]) != "secret" || p.started != started {
		t.Error("somebody else changed the sandbox")
	}
	// Whoever lost the role keeps what they have until it ends: they can stop
	// it, and not extend it or get another.
	if _, err := s.Extend(t.Context(), "retired", l.ID, 10*time.Minute); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
	if _, err := s.Apply(t.Context(), "retired", "three", Order{Template: "build"}); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
	if err := s.Stop(t.Context(), "retired", l.ID); err != nil {
		t.Error(err)
	}
	state(t, s, "alice", l.ID, "stopping")
	// From then on nothing works in it, for its owner either.
	for pattern := range s.endpoints() {
		if strings.Contains(pattern, "/files") || strings.HasPrefix(pattern, "POST /v1/leases/{id}") {
			if w := answer(s, request(pattern, "alice", l.ID, c.ID)); w.Code != 409 && !strings.HasSuffix(pattern, "/cancel") {
				t.Errorf("%s in a stopped sandbox: %d %s", pattern, w.Code, w.Body)
			}
		}
	}
}

// TestTemplateAccess: a template is for those it names and nobody else.
func TestTemplateAccess(t *testing.T) {
	s := ready(t, newFake(), Config{})
	d := build
	d.Allow = nil
	if n, err := s.Publish(t.Context(), "op", d); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	round := 0
	try := func(allow []string, who ...string) {
		t.Helper()
		round++
		d.Allow = allow
		if _, err := s.Publish(t.Context(), "op", d); err != nil {
			t.Fatal(err)
		}
		for token := range cast() {
			if token == "retired" {
				continue
			}
			offered, err := s.Offers(t.Context(), token)
			_, denied := s.Apply(t.Context(), token, fmt.Sprint(round), Order{Template: "build"})
			want := slices.Contains(who, token)
			if err != nil || (len(offered) == 1) != want || errors.Is(denied, ErrDenied) == want {
				t.Errorf("allow %v, %s: offered %v, apply %v", allow, token, offered, denied)
			}
		}
	}
	try(nil)
	try([]string{"app/org"}, "alice", "agent", "bob")
	try([]string{"app/org2", "app2/org"}, "carol", "moved", "mallory")
	try([]string{"app"}, "alice", "agent", "bob", "carol", "dave", "moved")
	if err := s.Disable(t.Context(), "op", "build", true); err != nil {
		t.Fatal(err)
	}
	try([]string{"app"})
}

// TestAdmission: no lease is admitted, and none queued before is started,
// unless this version of this backend is known to deny these networks.
func TestAdmission(t *testing.T) {
	ctx := t.Context()
	var reasons []string
	p := newFake()
	c := Config{Provider: p, Disk: Disk{Interval: time.Hour, MinFreeMiB: 100}, Refused: func(r string) { reasons = append(reasons, r) }}
	s := open(t, database(t), c)
	if _, err := s.Publish(ctx, "op", build); err != nil {
		t.Fatal(err)
	}
	n := 0
	refused := func(when, reason string) {
		t.Helper()
		n++
		reasons = nil
		w := answer(s, request("POST /v1/leases", "alice", "", ""))
		_, err := s.Apply(ctx, "alice", fmt.Sprint(n), Order{Template: "build"})
		if !errors.Is(err, ErrClosed) || !slices.Contains(reasons, reason) {
			t.Errorf("%s: %v for %v, answered %s", when, err, reasons, w.Body)
		}
	}
	execute(t, s, "INSERT INTO disk_readings VALUES($1,100,1000)", s.backend)
	refused("never verified", "unverified")
	attest(t, s, "1", true, false)
	refused("peers reach each other", "unverified")
	attest(t, s, "1", false, true)
	refused("the network is open", "unverified")
	attestAll(t, s, "1", true, true, false, true)
	refused("processes or memory are not limited", "unverified")
	attestAll(t, s, "1", true, true, true, false)
	refused("a sandbox can fill the machine's disk", "unverified")
	cfg := s.c
	cfg.Disk.Separate = true
	s = open(t, s.db, cfg)
	if err := s.Admits(ctx); err != nil {
		t.Errorf("a partition of its own: %v", err)
	}
	cfg.Disk.Separate = false
	s = open(t, s.db, cfg)
	attest(t, s, "0", true, true)
	refused("another version was verified", "unverified")
	attest(t, s, "1", true, true)
	l, err := s.Apply(ctx, "alice", "good", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	attest(t, s, "1", true, false)
	refused("the latest verification failed", "unverified")
	if again, err := s.Apply(ctx, "alice", "good", Order{Template: "build"}); err != nil || again.ID != l.ID {
		t.Errorf("a replay: %+v, %v", again, err)
	}
	if err := s.Sweep(ctx); !errors.Is(err, ErrClosed) || p.created != 0 {
		t.Errorf("queued work started: %v, %d", err, p.created)
	}
	attest(t, s, "1", true, true)
	p.change(func() { p.version = "2" })
	s.version.at = time.Time{}
	refused("the backend was upgraded", "unverified")
	attest(t, s, "2", true, true)
	execute(t, s, "UPDATE disk_readings SET free_mib=99")
	refused("the disk is full", "disk")
	execute(t, s, "UPDATE disk_readings SET free_mib=100,read_at=now()-interval '4 hours'")
	refused("the disk was not read lately", "disk")
	execute(t, s, "UPDATE disk_readings SET read_at=now()")
	sweep(t, s)
	state(t, s, "alice", l.ID, "running")
	// Another list of denied hosts is another policy.
	c.Identity, c.BackendID, c.Hosts = cast(), "demo", []netip.Prefix{netip.MustParsePrefix("11.0.0.2/32")}
	if s, err = New(ctx, s.db, c); err != nil {
		t.Fatal(err)
	}
	refused("the denied hosts changed", "unverified")
}

func TestQuotas(t *testing.T) {
	ctx := t.Context()
	s := ready(t, newFake(), Config{Limits: Limits{Leases: 2, CPU: 100, MemoryMiB: 1 << 20, TotalLeases: 4}})
	// Racing applicants get no more than the limit.
	results := make(chan error, 12)
	for i := range 12 {
		go func() {
			_, err := s.Apply(ctx, []string{"alice", "bob", "agent"}[i%3], fmt.Sprint(i), Order{Template: "build"})
			results <- err
		}()
	}
	admitted := 0
	for range 12 {
		if err := <-results; err == nil {
			admitted++
		} else if !errors.Is(err, ErrQuota) {
			t.Error(err)
		}
	}
	if admitted != 2 {
		t.Fatalf("%d leases of a tenant", admitted)
	}
	apply := func(token, key string) error { return second(s.Apply(ctx, token, key, Order{Template: "build"})) }
	if err := apply("dave", "1"); err != nil {
		t.Fatal("another tenant", err)
	}
	if err := s.SetQuota(ctx, "op", "app/user/dave", &Quota{Leases: 9, CPU: 1, MemoryMiB: 9999}); err != nil {
		t.Fatal(err)
	}
	if err := apply("dave", "2"); !errors.Is(err, ErrQuota) || !strings.Contains(err.Error(), "1 CPUs") {
		t.Fatal(err)
	}
	if err := s.SetQuota(ctx, "op", "app/user/dave", &Quota{Leases: 9, CPU: 9, MemoryMiB: 300}); err != nil {
		t.Fatal(err)
	}
	if err := apply("dave", "2"); !errors.Is(err, ErrQuota) || !strings.Contains(err.Error(), "300 MiB") {
		t.Fatal(err)
	}
	if err := s.SetQuota(ctx, "op", "app/user/dave", nil); err != nil {
		t.Fatal(err)
	}
	if err := apply("dave", "2"); err != nil {
		t.Fatal(err)
	}
	if err := apply("carol", "1"); !errors.Is(err, ErrQuota) || !strings.Contains(err.Error(), "no capacity") {
		t.Fatal(err)
	}
	page, err := s.audit.Query(ctx, queryAll)
	if err != nil || len(page.Events) != 4 {
		t.Fatalf("audit %+v, %v", page, err)
	}
}

// TestVersions: a lease keeps the version it was admitted with, whatever is
// published, disabled or rolled back; revoking ends it.
func TestVersions(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	one := begin(t, s, "alice", "one")
	next := build
	next.Image, next.MemoryMiB = digestB, 512
	if n, err := s.Publish(ctx, "op", next); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if n, err := s.Publish(ctx, "op", next); err != nil || n != 2 {
		t.Fatal("published twice", n, err)
	}
	two := begin(t, s, "alice", "two")
	if one.Version != 1 || two.Version != 2 || two.MemoryMiB != 512 || p.sandboxes["s1"].spec.Image != digestA || p.sandboxes["s2"].spec.Image != digestB {
		t.Fatal(one, two)
	}
	// The old one goes on, also in a controller that starts now.
	s = open(t, s.db, s.c)
	launch(t, s, "alice", one.ID, "k")
	if l, err := s.Extend(ctx, "alice", one.ID, 30*time.Minute); err != nil || l.Version != 1 || !l.Expires.After(one.Expires) {
		t.Fatal(l, err)
	}
	sweep(t, s)
	state(t, s, "alice", one.ID, "running")
	if err := s.Rollback(ctx, "op", "build", 1); err != nil {
		t.Fatal(err)
	}
	three := begin(t, s, "alice", "three")
	if three.Version != 1 {
		t.Fatal(three)
	}
	if err := s.Rollback(ctx, "op", "build", 9); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal(err)
	}
	if n, err := s.Revoke(ctx, "op", "build", 1); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if _, err := s.Start(ctx, "alice", one.ID, "k2", Run{Command: "true"}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	sweep(t, s)
	if l := state(t, s, "alice", one.ID, "ended"); l.EndReason != "revoked" {
		t.Fatal(l)
	}
	state(t, s, "alice", two.ID, "running")
	if err := s.Rollback(ctx, "op", "build", 1); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal("rolled back to a revoked version", err)
	}
	if _, err := s.Apply(ctx, "alice", "four", Order{Template: "build"}); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if err := s.Rollback(ctx, "op", "build", 2); err != nil {
		t.Fatal(err)
	}
	begin(t, s, "alice", "four")
	list, err := s.Templates(ctx)
	if err != nil || len(list) != 1 || *list[0].Current != 2 || len(list[0].Versions) != 2 || list[0].Versions[0].Leases != 2 || list[0].Versions[1].RevokedAt == nil {
		t.Fatalf("%+v, %v", list, err)
	}
}

func TestExtend(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	l := begin(t, s, "alice", "one")
	if _, err := s.Extend(ctx, "alice", l.ID, 61*time.Minute); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal("past the template's limit", err)
	}
	if got, err := s.Extend(ctx, "alice", l.ID, time.Second); err != nil || !got.Expires.Equal(l.Expires) {
		t.Fatal("shortened", got, err)
	}
	got, err := s.Extend(ctx, "alice", l.ID, 10*time.Minute)
	if err != nil || !got.Expires.Equal(p.sandboxes["s1"].expires) || !got.Expires.After(l.Expires) {
		t.Fatal(got, err)
	}
	// It ends while the provider is asked.
	p.during = func(call string) {
		if call == "extend" {
			execute(t, s, "UPDATE leases SET expires=now() WHERE id=$1", l.ID)
		}
	}
	if _, err = s.Extend(ctx, "alice", l.ID, 20*time.Minute); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	p.during = nil
	sweep(t, s)
	if l := state(t, s, "alice", l.ID, "ended"); l.EndReason != "expired" || len(p.sandboxes) != 0 {
		t.Fatal(l)
	}
	d := build
	d.Allow = nil
	l = begin(t, s, "alice", "two")
	if _, err := s.Publish(ctx, "op", d); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Extend(ctx, "alice", l.ID, 10*time.Minute); !errors.Is(err, ErrDenied) {
		t.Fatal("the template was withdrawn", err)
	}
}

// TestUnenforced: a sandbox whose network policy is not confirmed is never
// used and soon deleted.
func TestUnenforced(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	p.egressErr = isle.ErrUnenforced
	l, err := s.Apply(ctx, "alice", "one", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	again := func() { execute(t, s, "UPDATE leases SET retry_at=NULL WHERE id=$1", l.ID); sweep(t, s) }
	sweep(t, s)
	for range graceStarting - 1 {
		state(t, s, "alice", l.ID, "starting")
		if _, err := s.Start(ctx, "alice", l.ID, "k", Run{Command: "true"}); !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
		again()
	}
	state(t, s, "alice", l.ID, "stopping")
	again()
	if l := state(t, s, "alice", l.ID, "ended"); l.EndReason != "network_unenforced" || len(p.sandboxes) != 0 {
		t.Fatal(l)
	}
	// One that is slow to come up is used once it is confirmed.
	l, err = s.Apply(ctx, "alice", "two", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	p.change(func() { p.egressErr = nil })
	again()
	state(t, s, "alice", l.ID, "running")
	// A policy that vanishes later takes the sandbox out of use at once.
	p.change(func() { p.egressErr = isle.ErrUnenforced })
	again()
	state(t, s, "alice", l.ID, "starting")
	upload := func(path string) chan error {
		done := make(chan error, 1)
		go func() { done <- s.Upload(ctx, "alice", l.ID, path, strings.NewReader("x")) }()
		select {
		case err := <-done:
			t.Fatal("used without a policy", err)
		case <-time.After(300 * time.Millisecond):
		}
		return done
	}
	done := upload("/a")
	for range graceRunning {
		again()
	}
	if err := <-done; !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if l := state(t, s, "alice", l.ID, "ended"); l.EndReason != "network_unenforced" {
		t.Fatal(l)
	}
	if p.created != 2 || p.started != 0 {
		t.Fatal(p.created, p.started)
	}

	// One failed check alone holds calls up and fails none.
	p.change(func() { p.egressErr = nil })
	l = begin(t, s, "alice", "three")
	c := launch(t, s, "alice", l.ID, "k")
	p.change(func() { p.egressErr = isle.ErrUnenforced })
	again()
	state(t, s, "alice", l.ID, "starting")
	if out, err := s.Output(ctx, "alice", l.ID, c.ID, 0, 0); err != nil || out.Done || len(out.Data) != 0 {
		t.Fatal(out, err)
	}
	done = upload("/b")
	p.change(func() { p.egressErr = nil })
	again()
	state(t, s, "alice", l.ID, "running")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestUnreachable: a sandbox that runs is not in use before it answers.
func TestUnreachable(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	p.change(func() { p.agentErr = isle.ErrUnknown })
	l, err := s.Apply(ctx, "alice", "one", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	again := func() { execute(t, s, "UPDATE leases SET retry_at=NULL WHERE actual<>'gone'"); sweep(t, s) }
	sweep(t, s)
	state(t, s, "alice", l.ID, "starting")
	p.change(func() { p.agentErr = nil })
	again()
	state(t, s, "alice", l.ID, "running")
	// Later, that is for the commands to find out.
	p.change(func() { p.agentErr = isle.ErrUnknown })
	again()
	state(t, s, "alice", l.ID, "running")

	if l, err = s.Apply(ctx, "alice", "two", Order{Template: "build"}); err != nil {
		t.Fatal(err)
	}
	for range graceStarting + 2 {
		again()
	}
	if l := state(t, s, "alice", l.ID, "ended"); l.EndReason != "unreachable" || len(p.sandboxes) != 1 {
		t.Fatal(l, len(p.sandboxes))
	}
}

func TestCommands(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Commands: 2, OutputBytes: 10}})
	l := begin(t, s, "alice", "one")

	// A key starts one command, whoever repeats it how often.
	results := make(chan Command, 8)
	for range 8 {
		go func() {
			c, err := s.Start(ctx, "alice", l.ID, "k", Run{Command: "make", TimeoutSeconds: 60})
			if err != nil {
				t.Error(err)
			}
			results <- c
		}()
	}
	a := <-results
	for range 7 {
		if c := <-results; c.ID != a.ID {
			t.Error("another command", c, a)
		}
	}
	if p.started != 1 {
		t.Fatal(p.started)
	}
	if _, err := s.Start(ctx, "alice", l.ID, "k", Run{Command: "make install", TimeoutSeconds: 60}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	b := launch(t, s, "alice", l.ID, "k2")
	if _, err := s.Start(ctx, "alice", l.ID, "k3", Run{Command: "make"}); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	inspect(t, s, "alice", l.ID, a.ID, "running", "")

	// Output comes from where the reader left off, and the end is told once
	// the command ended and all is read.
	p.change(func() { p.sandboxes["s1"].commands["c2"].output = []byte("one ") })
	out, err := s.Output(ctx, "alice", l.ID, a.ID, 0, 0)
	if err != nil || string(out.Data) != "one " || out.Cursor != 4 || out.Done {
		t.Fatal(out, err)
	}
	go func() { time.Sleep(300 * time.Millisecond); p.end(3, time.Second, "two") }()
	if out, err = s.Output(ctx, "alice", l.ID, a.ID, out.Cursor, 10*time.Second); err != nil || string(out.Data) != "two" || !out.Done {
		t.Fatal(out, err)
	}
	if c := inspect(t, s, "alice", l.ID, a.ID, "failed", ""); *c.ExitCode != 3 || c.FinishedAt == nil {
		t.Fatal(c)
	}
	if c := inspect(t, s, "alice", l.ID, b.ID, "failed", ""); *c.ExitCode != 3 {
		t.Fatal(c)
	}

	c := launch(t, s, "alice", l.ID, "ok")
	go func() { time.Sleep(200 * time.Millisecond); p.end(0, time.Second, "") }()
	if c, err := s.Command(ctx, "alice", l.ID, c.ID, 10*time.Second); err != nil || c.State != "succeeded" || *c.ExitCode != 0 {
		t.Fatal(c, err)
	}
	c = launch(t, s, "alice", l.ID, "slow")
	p.end(-1, 60*time.Second, "")
	inspect(t, s, "alice", l.ID, c.ID, "timed_out", "")
	c = launch(t, s, "alice", l.ID, "killed")
	p.end(-1, 59*time.Second, "")
	inspect(t, s, "alice", l.ID, c.ID, "failed", "")
	c = launch(t, s, "alice", l.ID, "canceled")
	if c, err = s.Cancel(ctx, "alice", l.ID, c.ID); err != nil || c.State != "canceled" || *c.ExitCode != -1 {
		t.Fatal(c, err)
	}
	if c, err = s.Cancel(ctx, "alice", l.ID, c.ID); err != nil || c.State != "canceled" {
		t.Fatal("canceled twice", c, err)
	}

	// The watch ends a command that prints too much, and learns of the end
	// of one nobody asks about.
	c = launch(t, s, "alice", l.ID, "loud")
	p.change(func() {
		for _, x := range p.sandboxes["s1"].commands {
			if x.status.Running {
				x.output = []byte("0123456789")
			}
		}
	})
	if err := s.WatchCommands(ctx); err != nil {
		t.Fatal(err)
	}
	inspect(t, s, "alice", l.ID, c.ID, "running", "")
	p.change(func() {
		for _, x := range p.sandboxes["s1"].commands {
			if x.status.Running {
				x.output = append(x.output, "x"...)
			}
		}
	})
	for range 2 {
		if err := s.WatchCommands(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var stored string
	if err := s.db.Pool().QueryRow("SELECT state||' '||reason FROM commands WHERE id=$1", c.ID).Scan(&stored); err != nil || stored != "failed output_limit" {
		t.Fatal(stored, err)
	}

	p.change(func() { p.startErr = isle.ErrInvalid })
	if c, err = s.Start(ctx, "alice", l.ID, "nowhere", Run{Command: "x", Dir: "/nowhere"}); err != nil || c.State != "failed" || c.Reason != "not_started" {
		t.Fatal(c, err)
	}
	p.change(func() { p.startErr = nil })

	// The agent forgot the command.
	c = launch(t, s, "alice", l.ID, "forgotten")
	p.change(func() { clear(p.sandboxes["s1"].commands) })
	inspect(t, s, "alice", l.ID, c.ID, "unknown", "lost")
	c = launch(t, s, "alice", l.ID, "last")
	list, err := s.Commands(ctx, "alice", l.ID)
	if err != nil || len(list) != 10 || list[0].ID != c.ID {
		t.Fatal(len(list), err)
	}
	if err := s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	inspect(t, s, "alice", l.ID, c.ID, "canceled", "sandbox_ended")
	if _, err := s.Output(ctx, "alice", l.ID, c.ID, 0, 0); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

// TestLostStart: atoll never runs a command again whose start has no known
// outcome, whether the answer was lost or atoll died before or after asking.
func TestLostStart(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Commands: 1}})
	l := begin(t, s, "alice", "one")
	again := func(key, want string) {
		t.Helper()
		if c, err := s.Start(ctx, "alice", l.ID, key, Run{Command: "make", TimeoutSeconds: 60}); err != nil || c.State != "unknown" || c.Reason != want || p.started != 1 {
			t.Fatalf("%+v, %v, started %d", c, err, p.started)
		}
	}
	p.loseStart = true
	again("lost", "interrupted")
	p.loseStart = false
	again("lost", "interrupted")
	// It may still run, so it counts until it cannot.
	if _, err := s.Start(ctx, "alice", l.ID, "next", Run{Command: "make"}); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	execute(t, s, "UPDATE commands SET created_at=now()-interval '61 seconds'")

	// atoll dies while the provider is asked, before and after it acted.
	for _, key := range []string{"before", "after"} {
		if _, _, err := s.reserveCommand(ctx, l.ID, key, digest(l.ID, key, `{"command":"make","timeout_seconds":60}`), time.Minute); err != nil {
			t.Fatal(err)
		}
		c, err := s.Start(ctx, "alice", l.ID, key, Run{Command: "make", TimeoutSeconds: 60})
		if err != nil || c.State != "starting" || p.started != 1 {
			t.Fatal(c, err, p.started)
		}
		if err := s.WatchCommands(ctx); err != nil {
			t.Fatal(err)
		}
		inspect(t, s, "alice", l.ID, c.ID, "starting", "")
		execute(t, s, "UPDATE commands SET created_at=now()-interval '121 seconds' WHERE id=$1", c.ID)
		if err := s.WatchCommands(ctx); err != nil {
			t.Fatal(err)
		}
		again(key, "interrupted")
	}
	// The caller hangs up: the outcome is known all the same.
	gone, hangUp := context.WithCancel(ctx)
	p.during = func(call string) {
		if call == "start" {
			hangUp()
		}
	}
	if c, err := s.Start(gone, "alice", l.ID, "hung up", Run{Command: "make"}); err != nil || c.State != "running" {
		t.Fatal(c, err)
	}
}

// TestRecovery loses the answer to a creation, twice over with a new
// controller, and fails a deletion.
func TestRecovery(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	e, err := tide.New(tide.NewMemoryStore(), tide.Config{})
	if err != nil {
		t.Fatal(err)
	}
	hub, err := crew.New(crew.Config{Engine: e, Store: crew.NewMemoryStore(), Kinds: []crew.Kind{{Name: "task"}}})
	if err != nil {
		t.Fatal(err)
	}
	var seen operations
	s := ready(t, p, Config{Crew: hub, Limits: Limits{Leases: 1}, Layers: []writ.Layer{seen.middleware()}})
	p.loseCreate = true
	one, err := s.Apply(ctx, "alice", "one", Order{Template: "build", Env: map[string]string{"A": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) || p.sandboxes["s1"].spec.Env["A"] != "b" {
		t.Fatal(err)
	}
	state(t, s, "alice", one.ID, "starting")
	s = open(t, s.db, s.c)
	sweep(t, s)
	state(t, s, "alice", one.ID, "running")
	if p.created != 1 {
		t.Fatal(p.created)
	}
	a, err := s.Attach(ctx, one.ID, crew.Open{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Attach(ctx, one.ID, crew.Open{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Record(ctx, b.Session, "result"); err != nil {
		t.Fatal(err)
	}
	// A database failure is itself, not a stale lease.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.Attach(gone, one.ID, crew.Open{}); !errors.Is(err, context.Canceled) || errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err = s.Record(ctx, a.Session, "late"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err = s.Stop(ctx, "alice", one.ID); err != nil {
		t.Fatal(err)
	}
	p.deleteErr = isle.ErrUnknown
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err = hub.Heartbeat(ctx, b.Session); err == nil {
		t.Fatal("session still active")
	}
	if _, err = s.Apply(ctx, "bob", "q", Order{Template: "build"}); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	p.deleteErr = nil
	sweep(t, s)
	if l := state(t, s, "alice", one.ID, "ended"); l.Result != "result" || l.EndReason != "stopped" || l.Ended == nil {
		t.Fatal(l)
	}
	if _, err = s.Apply(ctx, "bob", "q", Order{Template: "build"}); err != nil {
		t.Fatal(err)
	}
	// Every write use case and transition ran through Config.Layers.
	for _, op := range []string{"controller.Bind", "templates.Publish", "leases.Apply", "leases.Stop", "leases.Reconcile", "leases.Expire",
		"leases.Claim", "leases.Observe", "leases.Release", "sessions.Attach", "sessions.Record"} {
		if !seen.has(op) {
			t.Errorf("%s did not run through the layers", op)
		}
	}
}

// TestAbsent: a lease whose creation left no trace frees its slot by itself
// ten minutes after its expiry, when lookups in a row found nothing, and not
// before, nor on the word of a provider that cannot tell.
func TestAbsent(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Leases: 1}})
	p.createErr = isle.ErrUnknown
	l, err := s.Apply(ctx, "alice", "one", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	look := func(want error) {
		t.Helper()
		execute(t, s, "UPDATE leases SET retry_at=NULL")
		if err := s.Sweep(ctx); !errors.Is(err, want) {
			t.Fatal(err)
		}
		if err := s.Sweep(ctx); err != nil {
			t.Fatal("no backoff", err)
		}
	}
	for range 5 {
		look(isle.ErrMissing)
	}
	execute(t, s, "UPDATE leases SET expires=now()-interval '9 minutes'")
	look(isle.ErrMissing)
	if _, err := s.Apply(ctx, "bob", "q", Order{Template: "build"}); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	execute(t, s, "UPDATE leases SET expires=now()-interval '11 minutes'")
	for _, broken := range []error{isle.ErrDenied, isle.ErrUnknown} {
		p.findErr = broken
		look(broken)
	}
	p.findErr = nil
	for range ReviewThreshold - 1 {
		look(isle.ErrMissing)
		if _, err := s.Apply(ctx, "bob", "q", Order{Template: "build"}); !errors.Is(err, ErrQuota) {
			t.Fatal("released too early", err)
		}
	}
	look(isle.ErrMissing)
	if l := state(t, s, "alice", l.ID, "ended"); l.EndReason != "absent" {
		t.Fatal(l)
	}
	if _, err := s.Apply(ctx, "bob", "q", Order{Template: "build"}); err != nil {
		t.Fatal(err)
	}
	page, err := s.audit.Query(ctx, queryAll)
	if err != nil || !slices.ContainsFunc(page.Events, func(e event) bool {
		return e.Action == "lease.release_absent" && e.Resource.ID == l.ID && e.Actor.ID == "atoll"
	}) {
		t.Fatalf("audit %+v, %v", page.Events, err)
	}
}

func TestResolveAbsent(t *testing.T) {
	for _, visible := range []bool{false, true} {
		t.Run(fmt.Sprint(visible), func(t *testing.T) {
			ctx := t.Context()
			p := newFake()
			s := ready(t, p, Config{Limits: Limits{Leases: 1}})
			l, err := s.Apply(ctx, "alice", "original", Order{Template: "build"})
			if err != nil {
				t.Fatal(err)
			}
			// Crash between durable claim and provider dispatch.
			execute(t, s, "UPDATE leases SET actual='uncertain',expires=now() WHERE id=$1", l.ID)
			for range ReviewThreshold {
				execute(t, s, "UPDATE leases SET retry_at=NULL WHERE id=$1", l.ID)
				if err = s.Sweep(ctx); !errors.Is(err, isle.ErrMissing) {
					t.Fatal(err)
				}
			}
			op, err := OpenOperator(ctx, s.db, Config{Provider: p, BackendID: "demo"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = OpenOperator(ctx, s.db, Config{Provider: p, BackendID: "wrong"}); !errors.Is(err, ErrBackend) {
				t.Fatal(err)
			}
			rows, err := op.Review(ctx)
			if err != nil || len(rows) != 1 || rows[0].Checks != ReviewThreshold || rows[0].CheckedAt == nil || rows[0].Failure != "not_visible" {
				t.Fatal(rows, err)
			}
			if visible {
				p.sandboxes["late"] = &fakeSandbox{ID: "late", Request: l.ID, State: "running"}
			}
			err = op.ResolveAbsent(ctx, l.ID, ReviewThreshold, "operator", "case-1")
			if visible {
				if !errors.Is(err, ErrStale) {
					t.Fatal(err)
				}
				execute(t, s, "UPDATE leases SET retry_at=NULL WHERE id=$1", l.ID)
				sweep(t, s)
				sweep(t, s)
				if len(p.sandboxes) != 0 {
					t.Fatal("late resource not reclaimed")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err = op.ResolveAbsent(ctx, l.ID, ReviewThreshold, "operator", "case-2"); !errors.Is(err, ErrStale) {
					t.Fatal(err)
				}
				var ref string
				if err = s.db.Pool().QueryRow("SELECT evidence_ref FROM lease_resolutions WHERE lease_id=$1", l.ID).Scan(&ref); err != nil || ref != "case-1" {
					t.Fatal(ref, err)
				}
			}
			if _, err = s.Apply(ctx, "alice", "new", Order{Template: "build"}); err != nil || p.created != 0 {
				t.Fatal(err, p.created)
			}
		})
	}
}

func TestBackendFence(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	l, err := s.Apply(ctx, "alice", "original", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	c := s.c
	c.BackendID = "another"
	if _, err = New(ctx, s.db, c); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
	if err = s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	next, err := New(ctx, s.db, c)
	if err != nil {
		t.Fatal(err)
	}
	attest(t, next, "1", true, true)
	if _, err = s.Apply(ctx, "alice", "stale", Order{Template: "build"}); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
	if _, err = next.Apply(ctx, "alice", "new", Order{Template: "build"}); err != nil {
		t.Fatal(err)
	}
}

// TestSweepInParallel: a creation that hangs holds up no other lease.
func TestSweepInParallel(t *testing.T) {
	p := newFake()
	s := ready(t, p, Config{Parallel: 3})
	release := make(chan struct{})
	var first atomic.Bool
	p.during = func(call string) {
		if call == "create" && first.CompareAndSwap(false, true) {
			<-release
		}
	}
	var ids []string
	for i := range 4 {
		l, err := s.Apply(t.Context(), "alice", fmt.Sprint(i), Order{Template: "build"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, l.ID)
	}
	done := make(chan error)
	go func() { done <- s.Sweep(t.Context()) }()
	running := func() (n int) {
		for _, id := range ids {
			if l, err := s.Get(t.Context(), "alice", id); err == nil && l.State == "running" {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(10 * time.Second); running() != 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the others wait for the one that hangs")
		}
	}
	close(release)
	if err := <-done; err != nil || running() != 4 {
		t.Fatal(err)
	}
}

// TestSweepStopsWhenCanceled: a sweep whose context ends reconciles no
// further lease.
func TestSweepStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reconciles atomic.Int32
	s := ready(t, newFake(), Config{Parallel: 1, Layers: []writ.Layer{writ.Middleware(func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		err := next(ctx)
		if call.Operation == "leases.Reconcile" && reconciles.Add(1) == 1 {
			cancel()
		}
		return err
	})}})
	for i := range 3 {
		if _, err := s.Apply(t.Context(), "alice", fmt.Sprint(i), Order{Template: "build"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sweep(ctx); !errors.Is(err, context.Canceled) || reconciles.Load() != 1 {
		t.Fatalf("%d reconciles: %v", reconciles.Load(), err)
	}
}

// TestNothingKept looks for what a caller sent in every table.
func TestNothingKept(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	l, err := s.Apply(ctx, "alice", "one", Order{Template: "build", Env: map[string]string{"TOKEN": "hunter2"}})
	if err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	if _, err := s.Start(ctx, "alice", l.ID, "k", Run{Command: "echo hunter2", Env: map[string]string{"B": "hunter2"}}); err != nil {
		t.Fatal(err)
	}
	p.end(0, time.Second, "hunter2")
	if err := s.WatchCommands(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(ctx, "alice", l.ID, "/hunter2", strings.NewReader("hunter2")); err != nil {
		t.Fatal(err)
	}
	tables, err := s.db.List[string](ctx, "SELECT table_name::text FROM information_schema.tables WHERE table_schema=current_schema()")
	if err != nil || len(tables) < 10 {
		t.Fatal(tables, err)
	}
	for _, table := range tables {
		rows, err := s.db.List[string](ctx, "SELECT row_to_json(x)::text FROM "+table+" x")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if strings.Contains(r, "hunter2") {
				t.Errorf("%s keeps %s", table, r)
			}
		}
	}
}

func TestFileLimit(t *testing.T) {
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{FileBytes: 4}})
	l := begin(t, s, "alice", "one")
	put := func(body string, length int64) int {
		r := httptest.NewRequest("PUT", "/v1/leases/"+l.ID+"/files?path=/a", strings.NewReader(body))
		r.ContentLength = length
		r.Header.Set("Authorization", "Bearer alice")
		return answer(s, r).Code
	}
	if a, b, c := put("1234", 4), put("12345", 5), put("12345", -1); a != 204 || b != 400 || c != 400 {
		t.Error(a, b, c)
	}
	p.change(func() {
		if string(p.sandboxes["s1"].files["/a"]) != "1234" {
			t.Error("oversized uploads changed the existing file")
		}
	})
	p.change(func() { p.sandboxes["s1"].files["/big"] = []byte("12345") })
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	r := request("GET /v1/leases/{id}/files", "alice", l.ID, "")
	r.URL.RawQuery, r.RequestURI = "path=/big", ""
	r.URL.Scheme, r.URL.Host = "http", srv.Listener.Addr().String()
	res, err := srv.Client().Do(r)
	if err == nil {
		b := make([]byte, 100)
		for err == nil {
			_, err = res.Body.Read(b)
		}
		res.Body.Close()
	}
	if err == nil || err.Error() == "EOF" {
		t.Error("a file cut off at the limit looks whole", err)
	}
	if w := answer(s, request("GET /v1/leases/{id}/files", "alice", l.ID, "")); w.Code != 404 {
		t.Error("a missing file", w.Code)
	}
}

// TestStopLeases is for whoever lost access: an operator lists what they
// have and ends it, and nothing else.
func TestStopLeases(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	one, two := begin(t, s, "alice", "one"), begin(t, s, "alice", "two")
	bob, mallory := begin(t, s, "bob", "one"), begin(t, s, "mallory", "one")
	launch(t, s, "alice", one.ID, "k")

	list := func(f LeaseFilter) (ids []string) {
		t.Helper()
		all, err := s.Leases(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range all {
			ids = append(ids, l.ID)
		}
		return ids
	}
	if got := list(LeaseFilter{}); !slices.Equal(got, []string{one.ID, two.ID, bob.ID, mallory.ID}) {
		t.Errorf("all: %v", got)
	}
	if got := list(LeaseFilter{Tenant: "app/org/org"}); !slices.Equal(got, []string{one.ID, two.ID, bob.ID}) {
		t.Errorf("of a tenant: %v", got)
	}
	if got := list(LeaseFilter{Actor: "alice", Tenant: "app2/org/org"}); !slices.Equal(got, []string{mallory.ID}) {
		t.Errorf("of an actor in a tenant: %v", got)
	}
	if got := list(LeaseFilter{Actor: "' OR 1=1 --"}); got != nil {
		t.Errorf("of nobody: %v", got)
	}
	l, err := s.Leases(ctx, LeaseFilter{ID: one.ID})
	if err != nil || len(l) != 1 || l[0].Actor != "alice" || l[0].Tenant != "app/org/org" || l[0].State != "running" || l[0].Sandbox != "s1" || l[0].Commands != 1 {
		t.Errorf("one: %+v, %v", l, err)
	}

	for _, f := range []LeaseFilter{{}, {ID: "x"}, {ID: strings.ToUpper(one.ID)}} {
		if n, err := s.StopLeases(ctx, "op", f); !errors.Is(err, isle.ErrInvalid) || n != 0 {
			t.Errorf("%+v: %d, %v", f, n, err)
		}
	}
	for _, f := range []LeaseFilter{{ID: someLease}, {ID: bob.ID, Actor: "alice"}, {Actor: "alcie"}, {Tenant: "app/org/other"}, {Actor: "mallory", Tenant: "app/org/org"}} {
		if n, err := s.StopLeases(ctx, "op", f); !errors.Is(err, isle.ErrMissing) || n != 0 {
			t.Errorf("%+v: %d, %v", f, n, err)
		}
	}
	if n, err := s.StopLeases(ctx, "op", LeaseFilter{ID: two.ID}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := s.StopLeases(ctx, "op", LeaseFilter{ID: two.ID}); err != nil || n != 0 {
		t.Errorf("one that ends already: %d, %v", n, err)
	}
	if n, err := s.StopLeases(ctx, "op", LeaseFilter{Actor: "alice", Tenant: "app/org/org"}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := s.StopLeases(ctx, "op", LeaseFilter{Actor: "alice", Tenant: "app/org/org"}); err != nil || n != 0 {
		t.Errorf("all of one end already: %d, %v", n, err)
	}
	if _, err := s.Start(ctx, "alice", one.ID, "late", Run{Command: "true"}); !errors.Is(err, ErrStale) {
		t.Errorf("a command in a stopped sandbox: %v", err)
	}
	sweep(t, s)
	sweep(t, s)
	for _, id := range []string{one.ID, two.ID} {
		if l := state(t, s, "alice", id, "ended"); l.EndReason != "operator" {
			t.Errorf("%+v", l)
		}
	}
	if got := list(LeaseFilter{}); !slices.Equal(got, []string{bob.ID, mallory.ID}) || len(p.sandboxes) != 2 {
		t.Errorf("left: %v, %d sandboxes", got, len(p.sandboxes))
	}
	state(t, s, "bob", bob.ID, "running")
	state(t, s, "mallory", mallory.ID, "running")
	recorded, err := s.db.List[string](ctx, "SELECT resource_id FROM wake_events WHERE action='lease.stop' AND actor_id='op' ORDER BY seq")
	if err != nil || !slices.Equal(recorded, []string{two.ID, one.ID}) {
		t.Errorf("recorded %v, %v", recorded, err)
	}
	if n, err := s.StopLeases(ctx, "op", LeaseFilter{Tenant: "app/org/org"}); err != nil || n != 1 {
		t.Errorf("a tenant: %d, %v", n, err)
	}
}

// TestAppDeleted: every sandbox of an app that Ward deleted ends, and nobody of
// it gets another. Another app keeps its own.
func TestAppDeleted(t *testing.T) {
	ctx := t.Context()
	s := ready(t, newFake(), Config{Limits: Limits{Leases: 5}})
	alice, agent := begin(t, s, "alice", "one"), begin(t, s, "agent", "one")
	if err := s.SetQuota(ctx, "op", "app/org/org", &Quota{Leases: 9, CPU: 9, MemoryMiB: 9999}); err != nil {
		t.Fatal(err)
	}
	// An app whose ID begins as this one's does.
	execute(t, s, `INSERT INTO leases SELECT (jsonb_populate_record(l, jsonb_build_object('id', gen_random_uuid(), 'tenant', 'app2/org/org', 'external_id', 'other'))).* FROM leases l WHERE id = $1`, alice.ID)
	execute(t, s, "INSERT INTO template_access VALUES ('build', 'app', 'late'), ('build', 'app2', '') ON CONFLICT DO NOTHING")
	if err := s.AppDeleted(ctx, "", time.Now()); !errors.Is(err, isle.ErrInvalid) {
		t.Errorf("no app: %v", err)
	}
	for range 2 { // told again, it changes nothing.
		if err := s.AppDeleted(ctx, "app", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for token, id := range map[string]string{"alice": alice.ID, "agent": agent.ID} {
		if l := state(t, s, token, id, "stopping"); l.EndReason != "revoked" {
			t.Errorf("%+v", l)
		}
		if _, err := s.Apply(ctx, token, "late", Order{Template: "build"}); !errors.Is(err, ErrDenied) {
			t.Errorf("%s gets another: %v", token, err)
		}
	}
	count := func(query string) int {
		t.Helper()
		n, err := s.db.Get[int](ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("SELECT count(*) FROM quotas WHERE starts_with(tenant,'app/')") + count("SELECT count(*) FROM template_access WHERE app_id='app'"); n != 0 {
		t.Errorf("%d limits and templates of the app are left", n)
	}
	if n := count("SELECT count(*) FROM leases WHERE tenant='app2/org/org' AND desired='running'"); n != 1 {
		t.Error("another app's sandbox ends")
	}
	if n := count("SELECT count(*) FROM template_access WHERE app_id='app2'"); n != 1 {
		t.Error("another app loses its template")
	}
	if n := count("SELECT count(*) FROM wake_events WHERE action='app.delete' AND resource_id='app'"); n != 1 {
		t.Errorf("%d records of it", n)
	}
}

// TestCallerDeleted: the sandboxes of whom Ward deleted end, wherever they
// are in their making, their places are free once the provider confirmed it,
// and no token gets them another. Everybody else keeps theirs.
func TestCallerDeleted(t *testing.T) {
	ctx, at := t.Context(), time.Now()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Leases: 3}})
	running := begin(t, s, "alice", "running")
	stopped := begin(t, s, "alice", "stopped")
	if err := s.Stop(ctx, "alice", stopped.ID); err != nil {
		t.Fatal(err)
	}
	moved := begin(t, s, "moved", "one") // alice in another organization
	bob, mallory, agent := begin(t, s, "bob", "one"), begin(t, s, "mallory", "one"), begin(t, s, "agent", "one")
	launch(t, s, "alice", running.ID, "k")
	// One whose creation has no answer yet, and one that only waits.
	p.change(func() { p.loseCreate = true })
	lost, err := s.Apply(ctx, "moved", "lost", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	p.change(func() { p.loseCreate = false })
	queued, err := s.Apply(ctx, "moved", "queued", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	created := p.created

	for _, in := range [][2]string{{"", "alice"}, {"app", ""}} {
		if err := s.CallerDeleted(ctx, in[0], in[1], at); !errors.Is(err, isle.ErrInvalid) {
			t.Errorf("%q: %v", in, err)
		}
	}
	// Told twice at once, and once more.
	told := make(chan error, 2)
	for range 2 {
		go func() { told <- s.CallerDeleted(ctx, "app", "alice", at) }()
	}
	if err := errors.Join(<-told, <-told, s.CallerDeleted(ctx, "app", "alice", at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct{ token, id, reason string }{
		{"alice", running.ID, "revoked"}, {"alice", stopped.ID, "stopped"}, {"moved", moved.ID, "revoked"}, {"moved", lost.ID, "revoked"}, {"moved", queued.ID, "revoked"},
	} {
		if got, err := s.Get(ctx, l.token, l.id); err != nil || got.State != "stopping" && got.State != "ended" || got.EndReason != l.reason {
			t.Errorf("%+v: %+v, %v", l, got, err)
		}
	}
	if _, err := s.Start(ctx, "alice", running.ID, "late", Run{Command: "true"}); !errors.Is(err, ErrStale) {
		t.Errorf("a command: %v", err)
	}
	if _, err := s.Extend(ctx, "alice", running.ID, 30*time.Minute); !errors.Is(err, ErrStale) {
		t.Errorf("an extension: %v", err)
	}
	// Neither a new request nor the replay of an old one is admitted.
	for _, key := range []string{"new", "running"} {
		for _, token := range []string{"alice", "moved"} {
			if _, err := s.Apply(ctx, token, key, Order{Template: "build"}); !errors.Is(err, ErrDenied) {
				t.Errorf("%s, %s: %v", token, key, err)
			}
		}
	}

	// While the provider does not delete, the places stay taken: the
	// organization has bob's, the machine's and alice's.
	p.change(func() { p.deleteErr = isle.ErrUnknown })
	if err := s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	state(t, s, "alice", running.ID, "stopping")
	if _, err := s.Apply(ctx, "bob", "two", Order{Template: "build"}); !errors.Is(err, ErrQuota) {
		t.Errorf("before the sandboxes are gone: %v", err)
	}
	p.change(func() { p.deleteErr = nil })
	sweep(t, s)
	sweep(t, s)
	if _, err := s.Apply(ctx, "bob", "two", Order{Template: "build"}); err != nil {
		t.Errorf("once they are gone: %v", err)
	}
	for _, l := range []struct{ token, id string }{{"alice", running.ID}, {"alice", stopped.ID}, {"moved", moved.ID}, {"moved", lost.ID}, {"moved", queued.ID}} {
		state(t, s, l.token, l.id, "ended")
	}
	if len(p.sandboxes) != 3 || p.created != created {
		t.Errorf("%d sandboxes left, %d created after the deletion", len(p.sandboxes), p.created-created)
	}
	state(t, s, "bob", bob.ID, "running")
	state(t, s, "agent", agent.ID, "running")
	state(t, s, "mallory", mallory.ID, "running")

	// A machine is deleted like a person.
	if err := s.CallerDeleted(ctx, "app", "machine_agent", at); err != nil {
		t.Fatal(err)
	}
	if l := state(t, s, "agent", agent.ID, "stopping"); l.EndReason != "revoked" {
		t.Errorf("%+v", l)
	}
	if _, err := s.Apply(ctx, "agent", "new", Order{Template: "build"}); !errors.Is(err, ErrDenied) {
		t.Errorf("a deleted machine: %v", err)
	}
	recorded, err := s.db.List[string](ctx, "SELECT resource_id FROM wake_events WHERE actor_kind='system' AND action IN ('lease.stop','caller.delete') ORDER BY resource_id")
	want := []string{running.ID, moved.ID, lost.ID, queued.ID, agent.ID, "alice", "machine_agent"}
	slices.Sort(want)
	if err != nil || !slices.Equal(recorded, want) {
		t.Errorf("recorded %v, %v; want %v", recorded, err, want)
	}
}

// TestDeletedWhileApplying: of applications that race a deletion, none leaves
// a sandbox running.
func TestDeletedWhileApplying(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Leases: 20}})
	done := make(chan error, 9)
	for i := range 8 {
		go func() {
			_, err := s.Apply(ctx, "dave", fmt.Sprint(i), Order{Template: "build"})
			if errors.Is(err, ErrDenied) {
				err = nil
			}
			done <- err
		}()
	}
	if err := s.SetQuota(ctx, "op", "app/user/dave", &Quota{Leases: 9, CPU: 9, MemoryMiB: 9999}); err != nil {
		t.Fatal(err)
	}
	go func() { done <- s.CallerDeleted(ctx, "app", "dave", time.Now()) }()
	for range 9 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	for range 3 {
		sweep(t, s)
	}
	left, err := s.db.Get[int](ctx, "SELECT (SELECT count(*) FROM leases WHERE actual<>'gone')+(SELECT count(*) FROM quotas)")
	if err != nil || left != 0 || len(p.sandboxes) != 0 {
		t.Errorf("%d rows, %d sandboxes left, %v", left, len(p.sandboxes), err)
	}
	// Limits of their own went with them, on record.
	cleared, err := s.db.List[string](ctx, "SELECT resource_id FROM wake_events WHERE actor_kind='system' AND action='quota.clear'")
	if err != nil || !slices.Equal(cleared, []string{"app/user/dave"}) {
		t.Errorf("quotas cleared: %v, %v", cleared, err)
	}
}

// TestRealPath asks where paths lead, for the owner of the sandbox alone, and
// takes no answer for a path that is none.
func TestRealPath(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{})
	l := begin(t, s, "alice", "one")
	p.change(func() {
		p.sandboxes["s1"].links = map[string]string{"/work/notes": "/work/.env", "/work/gone": "", "/work/odd": "../x", "/work/empty": " "}
	})
	for path, want := range map[string]string{"/work/a": "/work/a", "/work/notes": "/work/.env"} {
		if got, err := s.RealPath(ctx, "alice", l.ID, path); err != nil || got != want {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
	for path, want := range map[string]error{"/work/gone": isle.ErrMissing, "/work/odd": isle.ErrInvalid, "/work/empty": isle.ErrInvalid, "a": isle.ErrInvalid, "/a/../b": isle.ErrInvalid} {
		if got, err := s.RealPath(ctx, "alice", l.ID, path); !errors.Is(err, want) || got != "" {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
	p.change(func() { p.agentErr = isle.ErrTooLarge })
	if w := answer(s, request("GET /v1/leases/{id}/files/list", "alice", l.ID, "")); w.Code != 400 || !strings.Contains(w.Body.String(), "too much to list") {
		t.Errorf("a huge directory: %d %s", w.Code, w.Body)
	}
	if _, err := s.RealPath(ctx, "bob", l.ID, "/work/a"); !errors.Is(err, ErrDenied) {
		t.Errorf("somebody else: %v", err)
	}
	if w := answer(s, request("GET /v1/leases/{id}/files/real", "alice", l.ID, "")); w.Code != 200 || w.Body.String() != "{\"path\":\"/work/a\"}\n" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestLeaseJSON(t *testing.T) {
	s := ready(t, newFake(), Config{})
	w := answer(s, request("POST /v1/leases", "alice", "", ""))
	if w.Code != 403 {
		t.Fatal("a template that does not exist", w.Code)
	}
	r := httptest.NewRequest("POST", "/v1/leases", strings.NewReader(`{"template":"build","ttl_seconds":120}`))
	r.Header.Set("Authorization", "Bearer alice")
	r.Header.Set("Idempotency-Key", "k")
	w = answer(s, r)
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	keys := []string{}
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if strings.Join(keys, " ") != "cpu created_at expires_at id max_expires_at memory_mib state template version" || got["state"] != "queued" {
		t.Error(w.Body)
	}
}

var queryAll = wake.Query{Limit: 50}

type event = wake.Event

// A create refusal accompanied by an unconfirmed rollback still occupies its
// quota slot. After restart the controller finds, then deletes the instance.
func TestAmbiguousCreateRetainsQuotaUntilGone(t *testing.T) {
	p := newFake()
	ctx := t.Context()
	s := ready(t, p, Config{Limits: Limits{Leases: 1}})
	l, err := s.Apply(ctx, "alice", "uncertain", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	p.createErr = errors.Join(isle.ErrUnsupported, isle.ErrUnknown)
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatalf("expected uncertain outcome, got %v", err)
	}
	state(t, s, "alice", l.ID, "starting")
	if _, err = s.Apply(ctx, "alice", "next", Order{Template: "build"}); !errors.Is(err, ErrQuota) {
		t.Fatalf("unconfirmed resources released quota: %v", err)
	}
	// Model the surviving instance becoming visible only after the lost reply.
	p.createErr = nil
	_, err = p.Create(ctx, isle.Spec{Request: l.ID, Template: "build", Expires: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	s = open(t, s.db, s.c)
	sweep(t, s)
	if err = s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	if _, err = p.FindByRequest(ctx, l.ID); !errors.Is(err, isle.ErrMissing) {
		t.Fatal(err)
	}
	if _, err = s.Apply(ctx, "alice", "next", Order{Template: "build"}); err != nil {
		t.Fatalf("quota was not released after deletion: %v", err)
	}
}
