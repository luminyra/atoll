// Package atoll manages one versioned sandbox template with durable quotas.
package atoll

import (
	"context"
	"database/sql"

	"embed"
	"errors"
	"io/fs"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/ward/authz"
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
	BackendID string
	Template  isle.Spec
	TTL       time.Duration
	Limit     int
	Ward      Authority
	Provider  isle.Provider
	Crew      *crew.Hub
}

type Service struct {
	db                *cask.DB
	c                 Config
	backend, revision string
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

func (s *Service) actor(ctx context.Context, token string) (string, authz.Decision, error) {
	d, err := s.c.Ward.Check(ctx, token, authz.Check{Target: "atoll", Resource: s.c.Template.Template, Action: authz.CreateSandbox})
	if err != nil {
		return "", d, err
	}
	if d.Effect != authz.Allow || d.Actor.User == "" || d.Actor.App == "" {
		return "", d, authz.ErrDenied
	}
	tenant := d.Actor.App + "/user/" + d.Actor.User
	if d.Actor.Org != "" {
		tenant = d.Actor.App + "/org/" + d.Actor.Org
	}
	return tenant, d, nil
}

func (s *Service) Apply(ctx context.Context, token, key string) (l Lease, err error) {
	if key == "" || len(key) > 128 {
		return l, isle.ErrInvalid
	}
	tenant, d, err := s.actor(ctx, token)
	if err != nil {
		return l, err
	}
	err = s.db.Tx(ctx, func(ctx context.Context) error {
		tx := s.db.TxOf(ctx)
		var backend, revision string
		if err := tx.QueryRowContext(ctx, "SELECT backend,revision FROM controller_binding WHERE singleton FOR SHARE").Scan(&backend, &revision); err != nil {
			return err
		}
		if backend != s.backend || revision != s.revision {
			return ErrBackend
		}
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", tenant); err != nil {
			return err
		}
		var err error
		l, err = scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM leases WHERE tenant=$1 AND actor=$2 AND request=$3", tenant, d.Actor.User, key))
		if err == nil {
			if l.Revision != s.revision || l.Backend != s.backend {
				return ErrStale
			}
			return nil
		}
		if !errors.Is(err, errNotFound) {
			return err
		}
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM leases WHERE tenant=$1 AND actual<>'gone'", tenant).Scan(&count); err != nil {
			return err
		}
		if count >= s.c.Limit {
			return ErrQuota
		}
		l, err = scan(tx.QueryRowContext(ctx, `INSERT INTO leases(id,tenant,actor,request,decision,template,desired,actual,expires,backend,revision)
 VALUES($1,$2,$3,$4,$5,$6,'running','queued',now()+$7*interval '1 second',$8,$9) RETURNING `+columns,
			uuid.NewV7().String(), tenant, d.Actor.User, key, d.ID, s.c.Template.Template, s.c.TTL.Seconds(), s.backend, s.revision))
		return err
	})
	return
}

func (s *Service) Get(ctx context.Context, token, id string) (Lease, error) {
	tenant, d, err := s.actor(ctx, token)
	if err != nil {
		return Lease{}, err
	}
	l, err := scan(s.db.Pool().QueryRowContext(ctx, "SELECT "+columns+" FROM leases WHERE id=$1 AND tenant=$2 AND actor=$3 AND backend=$4", id, tenant, d.Actor.User, s.backend))
	if errors.Is(err, errNotFound) {
		err = authz.ErrDenied
	}
	return l, err
}

func (s *Service) Stop(ctx context.Context, token, id string) error {
	tenant, d, err := s.actor(ctx, token)
	if err != nil {
		return err
	}
	// One statement both checks the owner and stops the lease.
	res, err := s.db.Pool().ExecContext(ctx, "UPDATE leases SET desired='gone' WHERE id=$1 AND tenant=$2 AND actor=$3 AND backend=$4", id, tenant, d.Actor.User, s.backend)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return authz.ErrDenied
	}
	return nil
}
