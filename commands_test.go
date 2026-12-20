package atoll

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/ward/authz"
	"github.com/luminyra/writ"
)

// operations records the operations that ran through a layer.
type operations struct {
	mu   sync.Mutex
	list []string
}

func (o *operations) middleware() writ.Middleware {
	return func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		o.mu.Lock()
		o.list = append(o.list, call.Operation)
		o.mu.Unlock()
		return next(ctx)
	}
}

func (o *operations) has(op string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Contains(o.list, op)
}

func (o *operations) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	list := o.list
	o.list = nil
	return list
}

func TestTenantCommands(t *testing.T) {
	var seen operations
	var checks int
	s := &Service{}
	s.c.Template.Template = "test"
	s.c.Layers = []writ.Layer{seen.middleware()}
	s.c.Ward = decision(func(_ context.Context, token string, _ authz.Check) (authz.Decision, error) {
		checks++
		if token == "offline" {
			return authz.Decision{}, authz.ErrUnavailable
		}
		return authz.Decision{Effect: authz.Deny}, nil
	})
	ctx := t.Context()

	// An invalid key is refused before Ward is asked.
	if _, err := s.Apply(ctx, "test", ""); !errors.Is(err, isle.ErrInvalid) || checks != 0 {
		t.Fatalf("invalid key %v, checks %d", err, checks)
	}
	if _, err := s.Apply(ctx, "test", "req"); !errors.Is(err, authz.ErrDenied) || checks != 1 {
		t.Fatalf("denied %v, checks %d", err, checks)
	}
	if _, err := s.Get(ctx, "offline", "id"); !errors.Is(err, authz.ErrUnavailable) {
		t.Fatal(err)
	}
	if err := s.Stop(ctx, "test", "id"); !errors.Is(err, authz.ErrDenied) {
		t.Fatal(err)
	}
	// Exec asks Ward through Get.
	if _, err := s.Exec(ctx, "test", "id", "true"); !errors.Is(err, authz.ErrDenied) || checks != 4 {
		t.Fatalf("exec %v, checks %d", err, checks)
	}
	got := strings.Join(seen.take(), " ")
	if got != "leases.Apply leases.Apply leases.Get leases.Stop leases.Exec leases.Get" {
		t.Errorf("operations %q", got)
	}
}

func TestAuthorizeGrant(t *testing.T) {
	s := &Service{}
	s.c.Ward = decision(func(_ context.Context, token string, _ authz.Check) (authz.Decision, error) {
		a := authz.Actor{User: "u1", App: "a1"}
		if token == "org" {
			a.Org = "o1"
		}
		return authz.Decision{ID: "d1", Effect: authz.Allow, Actor: a}, nil
	})
	var g grant
	h := writ.Func[getLease, Lease](func(ctx context.Context, _ getLease) (Lease, error) {
		g = grantOf(ctx)
		return Lease{}, nil
	})
	get := writ.NewQuery("test.Get", h, s.authorize())
	for token, tenant := range map[string]string{"user": "a1/user/u1", "org": "a1/org/o1"} {
		if _, err := get.Handle(t.Context(), getLease{Token: token}); err != nil {
			t.Fatal(err)
		}
		if g != (grant{tenant: tenant, actor: "u1", decision: "d1"}) {
			t.Errorf("%s: grant %+v", token, g)
		}
	}
	// An input without a token is a programming error, not an allowed call.
	untokened := writ.NewQuery("test.Untokened", writ.Func[string, Lease](func(context.Context, string) (Lease, error) {
		t.Fatal("handler ran")
		return Lease{}, nil
	}), s.authorize())
	if _, err := untokened.Handle(t.Context(), "x"); err == nil {
		t.Fatal("no error")
	}
}

func TestTrustedCommandsValidate(t *testing.T) {
	var seen operations
	s := &Service{}
	s.c.Layers = []writ.Layer{seen.middleware()}
	ctx := t.Context()
	// What can never be recorded is stale before Crew is asked.
	for _, in := range []recordResult{
		{Session: crew.Session{Executor: "id"}, Ref: "r"},
		{Session: crew.Session{Executor: "id", Generation: 1}},
		{Session: crew.Session{Executor: "id", Generation: 1}, Ref: strings.Repeat("r", 129)},
	} {
		if err := s.Record(ctx, in.Session, in.Ref); !errors.Is(err, ErrStale) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	// Without a Crew Hub, a valid result is stale and Attach is unsupported.
	if err := s.Record(ctx, crew.Session{Executor: "id", Generation: 1}, "r"); !errors.Is(err, ErrStale) {
		t.Error(err)
	}
	if _, err := s.Attach(ctx, "id", crew.Open{}); !errors.Is(err, isle.ErrUnsupported) {
		t.Error(err)
	}
	// ResolveAbsent refuses an incomplete request before reading the lease.
	for _, in := range []resolveAbsent{
		{ID: "id", Checks: ReviewThreshold, Operator: " ", Evidence: "case"},
		{ID: "id", Checks: ReviewThreshold, Operator: "op", Evidence: ""},
		{ID: "id", Checks: ReviewThreshold - 1, Operator: "op", Evidence: "case"},
		{ID: "id", Checks: ReviewThreshold, Operator: strings.Repeat("o", 129), Evidence: "case"},
		{ID: "id", Checks: ReviewThreshold, Operator: "op", Evidence: strings.Repeat("e", 257)},
	} {
		if err := s.ResolveAbsent(ctx, in.ID, in.Checks, in.Operator, in.Evidence); !errors.Is(err, isle.ErrInvalid) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if got := strings.Join(seen.take(), " "); strings.Count(got, "sessions.Record") != 4 || strings.Count(got, "leases.ResolveAbsent") != 5 || !strings.Contains(got, "sessions.Attach") {
		t.Errorf("operations %q", got)
	}
}

func TestRefused(t *testing.T) {
	for _, err := range []error{authz.ErrDenied, ErrQuota, ErrStale, isle.ErrInvalid, isle.ErrUnsupported, errors.Join(ErrStale, errors.New("close"))} {
		if !refused(err) {
			t.Errorf("%v is not refused", err)
		}
	}
	for _, err := range []error{ErrBackend, authz.ErrUnavailable, isle.ErrUnknown, errors.New("down")} {
		if refused(err) {
			t.Errorf("%v is refused", err)
		}
	}
}

func TestLogLevels(t *testing.T) {
	var buf bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s := &Service{}
	s.c.Ward = decision(func(_ context.Context, token string, _ authz.Check) (authz.Decision, error) {
		if token == "offline" {
			return authz.Decision{}, authz.ErrUnavailable
		}
		return authz.Decision{Effect: authz.Deny}, nil
	})
	_, _ = s.Get(t.Context(), "test", "id")
	_, _ = s.Get(t.Context(), "offline", "id")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[1], "level=ERROR") ||
		!strings.Contains(lines[0], "operation=leases.Get") {
		t.Errorf("log %q", buf.String())
	}
}
