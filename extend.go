package atoll

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Extend lets a running lease of the caller live for ttl from now, up to the
// longest its template allowed when it was admitted. It never shortens a
// lease. It asks Ward again, and the template must still be offered to the
// caller.
func (s *Service) Extend(ctx context.Context, token, id string, ttl time.Duration) (Lease, error) {
	return s.cmd().extend.Handle(ctx, extendLease{Token: token, ID: id, TTL: ttl})
}

// extendLease is the input of Extend.
type extendLease struct {
	Token, ID string
	TTL       time.Duration
}

func (in extendLease) bearer() string { return in.Token }

func (in extendLease) Validate() error {
	if in.TTL < time.Second || in.TTL > 24*time.Hour {
		return refuse(isle.ErrInvalid, "ttl_seconds must be 1 to 86400")
	}
	return nil
}

// extend moves the provider's expiry first. When the lease then ended
// meanwhile, the reconciler still deletes the sandbox; the other way round,
// the provider would delete a sandbox the lease still promises.
type extend struct{ s *Service }

func (h extend) Handle(ctx context.Context, in extendLease) (Lease, error) {
	s, c := h.s, callerOf(ctx)
	l, err := s.live(ctx, in.ID)
	if err != nil {
		return Lease{}, err
	}
	ok, err := s.db.Get[bool](ctx, "SELECT "+offered+" FROM templates t WHERE t.name=@template", cask.Args{"template": l.Template, "app": c.App, "org": c.Org})
	if err != nil {
		return Lease{}, err
	}
	if !ok {
		return Lease{}, refuse(ErrDenied, "the template is no longer offered to you")
	}
	to := time.Now().Add(in.TTL).Truncate(time.Second)
	if to.After(l.MaxExpires) {
		return Lease{}, refuse(isle.ErrInvalid, fmt.Sprintf("the sandbox can live until %s at most", l.MaxExpires.UTC().Format(time.RFC3339)))
	}
	if !to.After(l.Expires) {
		return l.public(), nil
	}
	if err := s.c.Provider.Extend(ctx, l.ExternalID, to); err != nil {
		return Lease{}, err
	}
	return s.cmd().prolong.Handle(ctx, prolongLease{Lease: l, To: to})
}

// prolongLease is the input of Prolong.
type prolongLease struct {
	Lease lease
	To    time.Time
}

// prolong records the new expiry of a lease that still runs.
type prolong struct{ s *Service }

func (h prolong) Handle(ctx context.Context, in prolongLease) (Lease, error) {
	l, err := h.s.db.Get[lease](ctx, `UPDATE leases SET expires=greatest(expires,@to) WHERE id=@id AND desired='running' AND actual<>'gone' AND expires>now() AND max_expires>=@to RETURNING `+columns,
		cask.Args{"id": in.Lease.ID, "to": in.To})
	if errors.Is(err, cask.ErrNotFound) {
		return Lease{}, refuse(ErrStale, "the sandbox ended meanwhile")
	}
	return l.public(), err
}
