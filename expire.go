package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// expireLease is the input of Expire.
type expireLease struct{ ID string }

// expire loads a lease for Reconcile and, once it has expired, asks for it
// to end, in the same statement.
type expire struct{ s *Service }

func (h expire) Handle(ctx context.Context, in expireLease) (lease, error) {
	return h.s.db.Get[lease](ctx, `UPDATE leases SET end_reason=CASE WHEN expires<=now() AND desired='running' THEN 'expired' ELSE end_reason END,
 desired=CASE WHEN expires<=now() THEN 'gone' ELSE desired END WHERE id=@id RETURNING `+columns, cask.Args{"id": in.ID})
}
