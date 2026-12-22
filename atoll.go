// Package atoll manages one versioned sandbox template with durable quotas.
package atoll

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/ward/authz"
	"github.com/luminyra/writ"
)

var (
	ErrBackend = errors.New("atoll: restore original backend and drain active leases before switching")
	ErrQuota   = errors.New("atoll: limit reached")
	ErrStale   = errors.New("atoll: lease or session no longer current")
)

// errNotFound reports that no lease row matched. Callers outside the
// package see authz.ErrDenied instead, so that a lease of another tenant
// and a missing lease look the same.
var errNotFound = errors.New("atoll: lease not found")

type Authority interface {
	Check(context.Context, string, authz.Check) (authz.Decision, error)
}

type Config struct {
	// BackendID distinguishes clusters or accounts sharing the same endpoint.
	// It is required unless Provider implements isle.Identifier.
	BackendID string
	Template  isle.Spec
	TTL       time.Duration
	Limit     int
	Ward      Authority
	Provider  isle.Provider
	Crew      *crew.Hub
	// Layers wrap every use case and transition of the controller,
	// outermost first, such as otelwrit.Middleware(ins) of
	// github.com/luminyra/writ/otelwrit to trace and measure them.
	Layers []writ.Layer
}

type Service struct {
	db                *cask.DB
	c                 Config
	backend, revision string

	once     sync.Once
	commands commands
}

type Lease struct {
	ID, Request, Template, Desired, Actual string
	Backend                                string `json:"-"`
	Revision                               string `json:"-"`
	Checks                                 int
	CheckedAt, RetryAt                     *time.Time
	Failure                                string
	External                               string `json:"-"`
	Expires                                time.Time
	Generation                             int64
	Result                                 string
}

const columns = "id,request,template,desired,actual,external_id,expires,generation,result,backend,revision,checks,checked_at,retry_at,failure"

func scan(row interface{ Scan(...any) error }) (l Lease, err error) {
	err = row.Scan(&l.ID, &l.Request, &l.Template, &l.Desired, &l.Actual, &l.External, &l.Expires, &l.Generation, &l.Result, &l.Backend, &l.Revision, &l.Checks, &l.CheckedAt, &l.RetryAt, &l.Failure)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return
}

//go:embed migrations/*.sql
var migrations embed.FS

func New(ctx context.Context, db *cask.DB, c Config) (*Service, error) {
	if db == nil || c.Ward == nil || c.Provider == nil || c.Limit < 1 || c.TTL < time.Second || c.TTL > 24*time.Hour {
		return nil, isle.ErrInvalid
	}
	caps, err := c.Provider.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	spec := c.Template
	spec.Request = "check"
	spec.Expires = time.Now().Add(c.TTL)
	if err := spec.Validate(caps); err != nil {
		return nil, err
	}
	schema, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, schema); err != nil {
		return nil, err
	}
	s := &Service{db: db, c: c}
	if err := s.bind(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// actor asks Ward whether token may create sandboxes of the template and
// returns the caller's grant.
func (s *Service) actor(ctx context.Context, token string) (grant, error) {
	d, err := s.c.Ward.Check(ctx, token, authz.Check{Target: "atoll", Resource: s.c.Template.Template, Action: authz.CreateSandbox})
	if err != nil {
		return grant{}, err
	}
	if d.Effect != authz.Allow || d.Actor.User == "" || d.Actor.App == "" {
		return grant{}, authz.ErrDenied
	}
	tenant := d.Actor.App + "/user/" + d.Actor.User
	if d.Actor.Org != "" {
		tenant = d.Actor.App + "/org/" + d.Actor.Org
	}
	return grant{tenant: tenant, actor: d.Actor.User, decision: d.ID}, nil
}
