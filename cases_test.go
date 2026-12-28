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
	"time"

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

// counting counts how often Ward is asked.
type counting struct {
	Identity
	online int
}

func (c *counting) Builder(ctx context.Context, token string) (Caller, error) {
	c.online++
	return c.Identity.Builder(ctx, token)
}

func TestAuthentication(t *testing.T) {
	id := &counting{Identity: cast()}
	s := &Service{c: Config{Identity: id}}
	var got Caller
	h := writ.Func[getLease, Lease](func(ctx context.Context, _ getLease) (Lease, error) {
		got = callerOf(ctx)
		return Lease{}, nil
	})
	known := writ.NewCommand("test.Known", h, s.authenticate(false))
	builder := writ.NewCommand("test.Builder", h, s.authenticate(true))
	ctx := t.Context()
	for token, want := range map[string]error{"alice": nil, "retired": nil, "stranger": ErrUnauthenticated, "offline": authz.ErrUnavailable} {
		if _, err := known.Handle(ctx, getLease{Token: token}); !errors.Is(err, want) {
			t.Errorf("%s: %v", token, err)
		}
	}
	if id.online != 0 {
		t.Error("Ward was asked where the token is enough")
	}
	if _, err := builder.Handle(ctx, getLease{Token: "retired"}); !errors.Is(err, ErrDenied) {
		t.Errorf("a caller without the role: %v", err)
	}
	for token, tenant := range map[string]string{"alice": "app/org/org", "agent": "app/org/org", "dave": "app/user/dave", "mallory": "app2/org/org"} {
		if _, err := builder.Handle(ctx, getLease{Token: token}); err != nil || got.Tenant() != tenant {
			t.Errorf("%s: tenant %s, %v", token, got.Tenant(), err)
		}
	}
	// Ward must speak of the caller the token names, organization included.
	s.c.Identity = confused{cast()}
	if _, err := builder.Handle(ctx, getLease{Token: "alice"}); !errors.Is(err, ErrDenied) {
		t.Errorf("Ward named somebody else: %v", err)
	}
	// An input without a token is a programming error, not an allowed call.
	untokened := writ.NewCommand("test.Untokened", writ.Func[string, Lease](func(context.Context, string) (Lease, error) {
		t.Fatal("handler ran")
		return Lease{}, nil
	}), s.authenticate(false))
	if _, err := untokened.Handle(ctx, "x"); err == nil {
		t.Fatal("no error")
	}
}

type confused struct{ people }

func (c confused) Builder(ctx context.Context, _ string) (Caller, error) {
	return c.people.Builder(ctx, "moved")
}

// What is invalid is refused before Ward or the database are asked: the
// service has neither.
func TestValidation(t *testing.T) {
	s := &Service{c: Config{Identity: cast()}}
	ctx := t.Context()
	good := Order{Template: "t"}
	big := map[string]string{"A": strings.Repeat("x", maxEnvBytes)}
	for name, err := range map[string]error{
		"no key":          second(s.Apply(ctx, "alice", "", good)),
		"long key":        second(s.Apply(ctx, "alice", strings.Repeat("a", 129), good)),
		"no template":     second(s.Apply(ctx, "alice", "k", Order{})),
		"negative TTL":    second(s.Apply(ctx, "alice", "k", Order{Template: "t", TTLSeconds: -1})),
		"bad variable":    second(s.Apply(ctx, "alice", "k", Order{Template: "t", Env: map[string]string{"A=B": "x"}})),
		"egress variable": second(s.Apply(ctx, "alice", "k", Order{Template: "t", Env: map[string]string{"opensandbox_EGRESS_MODE": "dns"}})),
		"agent variable":  second(s.Apply(ctx, "alice", "k", Order{Template: "t", Env: map[string]string{"EXECD_X": "x"}})),
		"large variables": second(s.Apply(ctx, "alice", "k", Order{Template: "t", Env: big})),
		"short extension": second(s.Extend(ctx, "alice", "l", 0)),
		"long extension":  second(s.Extend(ctx, "alice", "l", 25*time.Hour)),
		"no command":      second(s.Start(ctx, "alice", "l", "k", Run{})),
		"no command key":  second(s.Start(ctx, "alice", "l", "", Run{Command: "true"})),
		"relative dir":    second(s.Start(ctx, "alice", "l", "k", Run{Command: "true", Dir: "x"})),
		"long timeout":    second(s.Start(ctx, "alice", "l", "k", Run{Command: "true", TimeoutSeconds: 86401})),
		"command env":     second(s.Start(ctx, "alice", "l", "k", Run{Command: "true", Env: map[string]string{"OPENSANDBOX_X": "x"}})),
		"negative wait":   second(s.Command(ctx, "alice", "l", "c", -1)),
		"negative cursor": second(s.Output(ctx, "alice", "l", "c", -1, 0)),
		"relative upload": s.Upload(ctx, "alice", "l", "../x", strings.NewReader("")),
		"unclean path":    second(s.Download(ctx, "alice", "l", "/a/../b")),
		"no list path":    second(s.Files(ctx, "alice", "l", "")),
		"remove nothing":  s.Remove(ctx, "alice", "l", ""),
	} {
		if !errors.Is(err, isle.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

func TestDefinition(t *testing.T) {
	good := Definition{Name: "python", Image: "r.example/python@sha256:" + strings.Repeat("0", 64), CPU: 1, MemoryMiB: 256, DefaultTTL: time.Minute, MaxTTL: time.Hour, Domains: []string{"pypi.org"}, Allow: []string{"app", "app/org"}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Definition){
		"tag for a digest": func(d *Definition) { d.Image = "python:3" },
		"name":             func(d *Definition) { d.Name = "A b" },
		"cpu":              func(d *Definition) { d.CPU = 0 },
		"memory":           func(d *Definition) { d.MemoryMiB = 1 },
		"disk":             func(d *Definition) { d.DiskMiB = -1 },
		"more than a day":  func(d *Definition) { d.MaxTTL = 25 * time.Hour },
		"default over max": func(d *Definition) { d.DefaultTTL = 2 * time.Hour },
		"both networks":    func(d *Definition) { d.Public = true },
		"address":          func(d *Definition) { d.Domains = []string{"10.0.0.1"} },
		"any domain":       func(d *Definition) { d.Domains = []string{"*"} },
		"access":           func(d *Definition) { d.Allow = []string{"*"} },
		"access of an org": func(d *Definition) { d.Allow = []string{"app/"} },
	} {
		d := good
		change(&d)
		if err := d.Validate(); !errors.Is(err, isle.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTrustedCommandsValidate(t *testing.T) {
	s := &Service{}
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
	for _, tenant := range []string{"", "app", "app/org", "app/team/x", "app/org/x/y"} {
		if err := s.SetQuota(ctx, "op", tenant, nil); !errors.Is(err, isle.ErrInvalid) {
			t.Errorf("tenant %q: %v", tenant, err)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, err := range []error{ErrUnauthenticated, ErrDenied, ErrQuota, ErrStale, ErrConflict, isle.ErrInvalid, isle.ErrUnsupported, errors.Join(ErrStale, errors.New("close"))} {
		if !refused(err) {
			t.Errorf("%v is not refused", err)
		}
	}
	for _, err := range []error{ErrBackend, ErrClosed, authz.ErrUnavailable, isle.ErrUnknown, errors.New("down")} {
		if refused(err) {
			t.Errorf("%v is refused", err)
		}
	}
}

// A log line names the operation and its fate, never what a caller sent.
func TestLog(t *testing.T) {
	var buf bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s := &Service{c: Config{Identity: cast()}}
	_, _ = s.Start(t.Context(), "stranger", "l", "k", Run{Command: "echo hunter2", Env: map[string]string{"A": "hunter2"}})
	_, _ = s.Start(t.Context(), "offline", "l", "k", Run{Command: "echo hunter2"})
	_, _ = s.Start(t.Context(), "alice", "l", "k", Run{Command: "echo hunter2", Dir: "hunter2"})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "level=INFO") || !strings.Contains(lines[1], "level=ERROR") ||
		!strings.Contains(lines[0], "operation=commands.Start") || strings.Contains(buf.String(), "hunter2") {
		t.Errorf("log %q", buf.String())
	}
}

func TestOutcome(t *testing.T) {
	for line, want := range map[string]string{
		"1.1.1.1 (1.1.1.1:80) open":                       "open",
		"nc: 10.0.0.1 (10.0.0.1:22): Connection refused":  "refused",
		"nc: 10.0.0.1 (10.0.0.1:22): Operation timed out": "blocked",
		"nc: 10.0.0.1 (10.0.0.1:22): Host is unreachable": "blocked",
		"nc: bad address 'example.com'":                   "blocked",
		"":                                                "unclear: ",
		"sh: nc: not found":                               "unclear: sh: nc: not found",
	} {
		if got := outcome(line); got != want {
			t.Errorf("%q: %q", line, got)
		}
	}
}

func TestCapped(t *testing.T) {
	for size, ok := range map[int]bool{0: true, 9: true, 10: true, 11: false, 5000: false} {
		c := &capped{r: strings.NewReader(strings.Repeat("x", size)), left: 10}
		var b bytes.Buffer
		n, err := b.ReadFrom(c)
		if (err == nil) != ok || c.over == ok || n != int64(min(size, 10)) {
			t.Errorf("%d bytes: read %d, %v", size, n, err)
		}
	}
}
