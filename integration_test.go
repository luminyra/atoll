//go:build integration

package atoll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/tick"
	"github.com/luminyra/tide"
	"github.com/luminyra/ward/authz"
	"github.com/luminyra/writ"
)

func database(t *testing.T) *cask.DB {
	t.Helper()
	dsn, err := url.Parse(os.Getenv("ATOLL_TEST_DATABASE_URL"))
	if err != nil || dsn.Host == "" {
		t.Fatal("use integration.sh")
	}
	open := func() *cask.DB {
		db, err := cask.Open("pgx", cask.PoolConfig{URL: dsn.String()}, cask.Config{Dialect: cask.Postgres})
		if err != nil {
			t.Fatal("database")
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	admin := open()
	schema := "test_" + strings.ReplaceAll(uuid.NewV7().String(), "-", "")
	if _, err := admin.Pool().Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Pool().Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	q := dsn.Query()
	q.Set("search_path", schema)
	dsn.RawQuery = q.Encode()
	return open()
}

func setup(t *testing.T, p isle.Provider) (*cask.DB, Config) {
	t.Helper()
	iam := database(t)
	if err := iam.Migrate(t.Context(), os.DirFS(os.Getenv("WARD_MIGRATIONS"))); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := iam.Pool().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	app, org := uuid.NewV7().String(), uuid.NewV7().String()
	exec("INSERT INTO pools VALUES ($1)", app)
	exec("INSERT INTO apps(id,name,created_at,pool_id) VALUES ($1,'test',now(),$1)", app)
	exec("INSERT INTO organizations VALUES ($1,$2,'demo',now())", org, app)
	users := map[string]authz.Actor{}
	for _, name := range []string{"alice", "bob", "denied"} {
		u := uuid.NewV7().String()
		users[name] = authz.Actor{User: u, App: app, Org: org, Session: uuid.NewV7().String()}
		exec("INSERT INTO users(id,pool_id,display_name,password_hash,status,created_at,updated_at,version) VALUES ($1,$2,'demo','x','active',now(),now(),1)", u, app)
		exec("INSERT INTO organization_members VALUES ($1,$2,'sandbox_builder',now())", org, u)
		if name != "denied" {
			exec("INSERT INTO app_roles VALUES ($1,$2,'sandbox_builder')", app, u)
		}
	}
	handler, err := authz.Handler(iam.Pool(), func(_ context.Context, token string) (authz.Actor, error) {
		a, ok := users[token]
		if !ok {
			return authz.Actor{}, authz.ErrDenied
		}
		return a, nil
	}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	a, err := authz.NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	e, err := tide.New(tide.NewMemoryStore(), tide.Config{})
	if err != nil {
		t.Fatal(err)
	}
	hub, err := crew.New(crew.Config{Engine: e, Store: crew.NewMemoryStore(), Kinds: []crew.Kind{{Name: "task"}}})
	if err != nil {
		t.Fatal(err)
	}
	return database(t), Config{BackendID: "demo", Ward: a, Provider: p, Crew: hub, TTL: time.Minute, Limit: 1, Template: isle.Spec{Template: "build", Image: "alpine:3.23", CPU: 1, MemoryMiB: 256}}
}

type lost struct {
	isle.Instance
	creates       atomic.Int32
	fail, deleted bool
}

func (*lost) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{}, nil
}

func (p *lost) Create(_ context.Context, s isle.Spec) (isle.Instance, error) {
	p.creates.Add(1)
	p.Instance = isle.Instance{ID: "one", Request: s.Request, State: "running"}
	return isle.Instance{}, isle.ErrUnknown
}

func (p *lost) FindByRequest(_ context.Context, key string) (isle.Instance, error) {
	if key != p.Request {
		return isle.Instance{}, isle.ErrMissing
	}
	return p.Instance, nil
}

func (p *lost) Get(context.Context, string) (isle.Instance, error) {
	if p.deleted {
		return isle.Instance{}, isle.ErrMissing
	}
	return p.Instance, nil
}

func (p *lost) Delete(context.Context, string) error {
	if p.fail {
		return isle.ErrUnknown
	}
	p.deleted = true
	return nil
}

func TestRecovery(t *testing.T) {
	ctx := t.Context()
	p := &lost{fail: true}
	db, c := setup(t, p)
	var seen operations
	c.Layers = []writ.Layer{seen.middleware()}
	s, err := New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Apply(ctx, "denied", "q"); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
	ch := make(chan Lease, 12)
	for i := range 12 {
		go func() {
			l, err := s.Apply(ctx, "alice", fmt.Sprint(i))
			if err != nil && !errors.Is(err, ErrQuota) {
				t.Error(err)
			}
			ch <- l
		}()
	}
	var one Lease
	for range 12 {
		l := <-ch
		if l.ID != "" {
			if one.ID != "" {
				t.Fatal("over quota")
			}
			one = l
		}
	}
	if one.ID == "" {
		t.Fatal("no lease")
	}
	if _, err = s.Get(ctx, "bob", one.ID); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	s, err = New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); err != nil || p.creates.Load() != 1 {
		t.Fatal(err, p.creates.Load())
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
	// Another member of the tenant cannot stop alice's lease, and an
	// unknown lease is denied rather than stopped silently.
	if err = s.Stop(ctx, "bob", one.ID); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
	if err = s.Stop(ctx, "alice", uuid.NewV7().String()); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
	if l, err := s.Get(ctx, "alice", one.ID); err != nil || l.Desired != "running" {
		t.Fatal(l, err)
	}
	if err = s.Stop(ctx, "alice", one.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err = c.Crew.Heartbeat(ctx, b.Session); err == nil {
		t.Fatal("session still active")
	}
	if _, err = s.Apply(ctx, "bob", "q"); !errors.Is(err, ErrQuota) {
		t.Fatal(err)
	}
	p.fail = false
	if err = s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Get(ctx, "alice", one.ID); err != nil || l.Actual != "gone" || l.Result != "result" {
		t.Fatal(l, err)
	}
	if _, err = s.Apply(ctx, "bob", "q"); err != nil {
		t.Fatal(err)
	}
	// Every use case and transition ran through Config.Layers.
	for _, op := range []string{"controller.Bind", "leases.Apply", "leases.Get", "leases.Stop", "leases.Reconcile", "leases.Expire",
		"leases.Claim", "leases.Observe", "leases.Release", "sessions.Attach", "sessions.Record"} {
		if !seen.has(op) {
			t.Errorf("%s did not run through the layers", op)
		}
	}
}

// TestSweepStopsWhenCanceled: a sweep whose context ends reconciles no
// further lease.
func TestSweepStopsWhenCanceled(t *testing.T) {
	p := &lost{fail: true}
	db, c := setup(t, p)
	c.Limit = 3
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reconciles atomic.Int32
	c.Layers = []writ.Layer{writ.Middleware(func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		err := next(ctx)
		if call.Operation == "leases.Reconcile" && reconciles.Add(1) == 1 {
			cancel()
		}
		return err
	})}
	s, err := New(t.Context(), db, c)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := s.Apply(t.Context(), "alice", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sweep(ctx); !errors.Is(err, context.Canceled) || reconciles.Load() != 1 {
		t.Fatalf("%d reconciles: %v", reconciles.Load(), err)
	}
}

func TestLocal(t *testing.T) {
	if os.Getenv("ISLE_ORIGIN") == "" {
		t.Skip("run with isle/opensandbox/local.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	p, err := opensandbox.New(os.Getenv("ISLE_ORIGIN"), os.Getenv("OPENSANDBOX_SERVER_API_KEY"), "atoll-test")
	if err != nil {
		t.Fatal(err)
	}
	db, c := setup(t, p)
	s, err := New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	apply := func() Lease {
		r := httptest.NewRequest("POST", "/v1/leases", nil)
		r.Header.Set("Authorization", "Bearer alice")
		r.Header.Set("Idempotency-Key", "demo")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var l Lease
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &l) != nil {
			t.Fatal(w.Code)
		}
		return l
	}
	l := apply()
	if l.ID == "" || apply().ID != l.ID {
		t.Fatal("replay")
	}
	defer func() {
		if l.External != "" {
			p.Delete(context.Background(), l.External)
		}
	}()
	for l.Actual != "running" {
		if err = s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		l, err = s.Get(ctx, "alice", l.ID)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	out, err := s.Exec(ctx, "alice", l.ID, "mkdir -p /tmp/work && echo atoll >/tmp/work/demo && cat /tmp/work/demo")
	if err != nil || strings.TrimSpace(out) != "atoll" {
		t.Fatal(out, err)
	}
	s, err = New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "alice", l.ID); err != nil || got.External != l.External {
		t.Fatal(got, err)
	}
	if _, err = db.Pool().Exec("UPDATE leases SET expires=now()+interval '1 second' WHERE id=$1", l.ID); err != nil {
		t.Fatal(err)
	}
	var sched tick.Scheduler
	sched.Add(s.Job(300 * time.Millisecond))
	if err = sched.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer sched.Shutdown(context.Background())
	for {
		got, err := s.Get(ctx, "alice", l.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Actual == "gone" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err = p.Get(ctx, l.External); !errors.Is(err, isle.ErrMissing) {
		t.Fatal(err)
	}
	if _, err = s.Apply(ctx, "alice", "next"); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateUpgrade(t *testing.T) {
	ctx := t.Context()
	p := &lost{}
	db, c := setup(t, p)
	s, err := New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Apply(ctx, "alice", "original")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); !errors.Is(err, isle.ErrUnknown) {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	c.Template.Template = "v2"
	s, err = New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Pool().Exec("UPDATE leases SET expires=now() WHERE id=$1", l.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); err != nil || !p.deleted {
		t.Fatal(err, p.deleted)
	}
	if _, err = s.Apply(ctx, "alice", "new"); err != nil {
		t.Fatal(err)
	}
}

// TestOldLabels checks that atoll does not start over sandboxes created under
// the labels before isle-owner, which it could neither find nor delete.
func TestOldLabels(t *testing.T) {
	ctx := t.Context()
	p, err := opensandbox.New("http://127.0.0.1:1", "key", "atoll")
	if err != nil {
		t.Fatal(err)
	}
	db, c := setup(t, p)
	if _, err = New(ctx, db, c); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewV7().String()
	if _, err = db.Pool().Exec(`INSERT INTO leases(id,tenant,actor,request,decision,template,desired,actual,external_id,expires,backend)
 VALUES($1,'t','a','r','d','build','running','running','one',now(),'*opensandbox.Provider:opensandbox:http://127.0.0.1:1/v1|demo')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = New(ctx, db, c); !errors.Is(err, ErrBackend) {
		t.Fatalf("started over a sandbox with the old labels: %v", err)
	}
	if _, err = db.Pool().Exec("UPDATE leases SET actual='gone' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err = New(ctx, db, c); err != nil {
		t.Fatal(err)
	}
}

func TestBackendFence(t *testing.T) {
	ctx := t.Context()
	p := &lost{}
	db, c := setup(t, p)
	s, err := New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Apply(ctx, "alice", "original")
	if err != nil {
		t.Fatal(err)
	}
	c.BackendID = "another"
	if _, err = New(ctx, db, c); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
	if err = s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := New(ctx, db, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Apply(ctx, "alice", "stale"); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
	if _, err = next.Apply(ctx, "alice", "new"); err != nil {
		t.Fatal(err)
	}
}

func TestUnconfirmed(t *testing.T) {
	for _, visible := range []bool{false, true} {
		t.Run(fmt.Sprint(visible), func(t *testing.T) {
			ctx := t.Context()
			p := &lost{}
			db, c := setup(t, p)
			s, err := New(ctx, db, c)
			if err != nil {
				t.Fatal(err)
			}
			l, err := s.Apply(ctx, "alice", "original")
			if err != nil {
				t.Fatal(err)
			}
			// Crash between durable claim and provider dispatch.
			if _, err = db.Pool().Exec("UPDATE leases SET actual='uncertain',expires=now() WHERE id=$1", l.ID); err != nil {
				t.Fatal(err)
			}
			for range ReviewThreshold {
				if _, err = db.Pool().Exec("UPDATE leases SET retry_at=NULL WHERE id=$1", l.ID); err != nil {
					t.Fatal(err)
				}
				if err = s.Sweep(ctx); !errors.Is(err, isle.ErrMissing) {
					t.Fatal(err)
				}
				if err = s.Sweep(ctx); err != nil {
					t.Fatal("backoff", err)
				}
			}
			reviewer, err := OpenReviewer(ctx, db, p, c.BackendID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = OpenReviewer(ctx, db, p, "wrong"); !errors.Is(err, ErrBackend) {
				t.Fatal(err)
			}
			rows, err := reviewer.Review(ctx)
			if err != nil || len(rows) != 1 || rows[0].Checks != ReviewThreshold || rows[0].CheckedAt == nil {
				t.Fatal(rows, err)
			}
			if _, err = s.Apply(ctx, "alice", "new"); !errors.Is(err, ErrQuota) {
				t.Fatal(err)
			}
			if visible {
				p.Instance = isle.Instance{ID: "late", Request: l.ID, State: "running"}
			}
			err = reviewer.ResolveAbsent(ctx, l.ID, ReviewThreshold, "operator", "case-1")
			if visible {
				if !errors.Is(err, ErrStale) {
					t.Fatal(err)
				}
				if _, err = db.Pool().Exec("UPDATE leases SET retry_at=NULL WHERE id=$1", l.ID); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err = s.Sweep(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if !p.deleted {
					t.Fatal("late resource not reclaimed")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err = reviewer.ResolveAbsent(ctx, l.ID, ReviewThreshold, "operator", "case-2"); !errors.Is(err, ErrStale) {
					t.Fatal(err)
				}
				var ref string
				if err = db.Pool().QueryRow("SELECT evidence_ref FROM lease_resolutions WHERE lease_id=$1", l.ID).Scan(&ref); err != nil || ref != "case-1" {
					t.Fatal(ref, err)
				}
			}
			if _, err = s.Apply(ctx, "alice", "new"); err != nil || p.creates.Load() != 0 {
				t.Fatal(err, p.creates.Load())
			}
		})
	}
}
