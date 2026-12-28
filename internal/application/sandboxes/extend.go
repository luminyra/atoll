package sandboxes

import (
	"context"
	"fmt"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Extend lets a running lease of the caller live for ttl from now, up to its
// MaxExpires.
func (s *Service) Extend(ctx context.Context, token, id string, ttl time.Duration) (sandbox.Lease, error) {
	return s.cmd().extend.Handle(ctx, extendLease{Token: token, ID: id, TTL: ttl})
}

type extendLease struct {
	Token, ID string
	TTL       time.Duration
}

func (in extendLease) Bearer() string { return in.Token }

func (in extendLease) Validate() error {
	if in.TTL < time.Second || in.TTL > 24*time.Hour {
		return sandbox.Refuse(sandbox.ErrInvalid, "ttl_seconds must be 1 to 86400")
	}
	return nil
}

type extend struct{ s *Service }

func (h extend) Handle(ctx context.Context, in extendLease) (sandbox.Lease, error) {
	s, c := h.s, callerOf(ctx)
	l, err := s.live(ctx, in.ID)
	if err != nil {
		return sandbox.Lease{}, err
	}
	ok, err := s.c.Store.IsTemplateOffered(ctx, l.Template, c)
	if err != nil {
		return sandbox.Lease{}, err
	}
	if !ok {
		return sandbox.Lease{}, sandbox.Refuse(sandbox.ErrDenied, "the template is no longer offered to you")
	}
	to := time.Now().Add(in.TTL).Truncate(time.Second)
	if to.After(l.MaxExpires) {
		return sandbox.Lease{}, sandbox.Refuse(sandbox.ErrInvalid, fmt.Sprintf("the sandbox can live until %s at most", l.MaxExpires.UTC().Format(time.RFC3339)))
	}
	if !to.After(l.Expires) {
		return l.Public(), nil
	}
	if err := s.c.Provider.Extend(ctx, l.ExternalID, to); err != nil {
		return sandbox.Lease{}, err
	}
	return s.cmd().prolong.Handle(ctx, prolongLease{Lease: l, To: to})
}

type prolongLease struct {
	Lease sandbox.LeaseRecord
	To    time.Time
}

type prolong struct{ s *Service }

func (h prolong) Handle(ctx context.Context, in prolongLease) (sandbox.Lease, error) {
	l, err := h.s.c.Store.ProlongLease(ctx, in.Lease.ID, in.To)
	if err != nil {
		return sandbox.Lease{}, err
	}
	return l.Public(), nil
}
