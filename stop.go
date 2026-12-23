package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// Stop asks for the lease id of the caller of token to end; the reconciler
// deletes its sandbox. It needs no role: whoever lost it may still end what
// they started. A lease of another caller, or of another backend, is
// ErrDenied, like a missing one.
func (s *Service) Stop(ctx context.Context, token, id string) error {
	_, err := s.cmd().stop.Handle(ctx, stopLease{Token: token, ID: id})
	return err
}

// stopLease is the input of Stop.
type stopLease struct{ Token, ID string }

func (in stopLease) bearer() string { return in.Token }

type stop struct{ s *Service }

func (h stop) Handle(ctx context.Context, in stopLease) (struct{}, error) {
	c := callerOf(ctx)
	// One statement both checks the owner and stops the lease.
	res, err := h.s.db.Exec(ctx, "UPDATE leases SET end_reason=CASE WHEN desired='running' THEN 'stopped' ELSE end_reason END, desired='gone' WHERE id=@id AND tenant=@tenant AND actor=@actor AND backend=@backend",
		cask.Args{"id": in.ID, "tenant": c.tenant(), "actor": c.ID, "backend": h.s.backend})
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return struct{}{}, err
	} else if n != 1 {
		return struct{}{}, ErrDenied
	}
	return struct{}{}, nil
}
