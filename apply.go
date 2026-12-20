package atoll

import (
	"context"
	"errors"
	"uuid"

	"github.com/luminyra/isle"
)

// Apply admits a lease of the template for the caller of token, or returns
// the lease that an earlier Apply with the same idempotency key admitted.
// It returns ErrQuota when the caller's tenant holds Config.Limit leases
// that are not gone, and ErrBackend when another controller has taken over.
func (s *Service) Apply(ctx context.Context, token, key string) (Lease, error) {
	return s.cmd().apply.Handle(ctx, applyLease{Token: token, Key: key})
}

// applyLease is the input of Apply. Key is the caller's idempotency key.
type applyLease struct{ Token, Key string }

func (in applyLease) bearer() string { return in.Token }

func (in applyLease) Validate() error {
	if in.Key == "" || len(in.Key) > 128 {
		return isle.ErrInvalid
	}
	return nil
}

// apply runs in a transaction that holds the controller binding and the
// tenant's advisory lock, so that a takeover or a concurrent Apply of the
// tenant cannot admit a lease past the limit.
type apply struct{ s *Service }

func (h apply) Handle(ctx context.Context, in applyLease) (Lease, error) {
	s, g, tx := h.s, grantOf(ctx), h.s.db.Conn(ctx)
	var backend, revision string
	if err := tx.QueryRowContext(ctx, "SELECT backend,revision FROM controller_binding WHERE singleton FOR SHARE").Scan(&backend, &revision); err != nil {
		return Lease{}, err
	}
	if backend != s.backend || revision != s.revision {
		return Lease{}, ErrBackend
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", g.tenant); err != nil {
		return Lease{}, err
	}
	l, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM leases WHERE tenant=$1 AND actor=$2 AND request=$3", g.tenant, g.actor, in.Key))
	if err == nil {
		if l.Revision != s.revision || l.Backend != s.backend {
			return Lease{}, ErrStale
		}
		return l, nil
	}
	if !errors.Is(err, errNotFound) {
		return Lease{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM leases WHERE tenant=$1 AND actual<>'gone'", g.tenant).Scan(&count); err != nil {
		return Lease{}, err
	}
	if count >= s.c.Limit {
		return Lease{}, ErrQuota
	}
	return scan(tx.QueryRowContext(ctx, `INSERT INTO leases(id,tenant,actor,request,decision,template,desired,actual,expires,backend,revision)
 VALUES($1,$2,$3,$4,$5,$6,'running','queued',now()+$7*interval '1 second',$8,$9) RETURNING `+columns,
		uuid.NewV7().String(), g.tenant, g.actor, in.Key, g.decision, s.c.Template.Template, s.c.TTL.Seconds(), s.backend, s.revision))
}
