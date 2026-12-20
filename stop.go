package atoll

import (
	"context"

	"github.com/luminyra/ward/authz"
)

// Stop asks for the lease id of the caller of token to end; the reconciler
// deletes its sandbox. A lease of another caller, or of another backend, is
// authz.ErrDenied, like a missing one.
func (s *Service) Stop(ctx context.Context, token, id string) error {
	_, err := s.cmd().stop.Handle(ctx, stopLease{Token: token, ID: id})
	return err
}

// stopLease is the input of Stop.
type stopLease struct{ Token, ID string }

func (in stopLease) bearer() string { return in.Token }

type stop struct{ s *Service }

func (h stop) Handle(ctx context.Context, in stopLease) (struct{}, error) {
	g := grantOf(ctx)
	// One statement both checks the owner and stops the lease.
	res, err := h.s.db.Conn(ctx).ExecContext(ctx, "UPDATE leases SET desired='gone' WHERE id=$1 AND tenant=$2 AND actor=$3 AND backend=$4",
		in.ID, g.tenant, g.actor, h.s.backend)
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return struct{}{}, err
	} else if n != 1 {
		return struct{}{}, authz.ErrDenied
	}
	return struct{}{}, nil
}
