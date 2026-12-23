package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// claimLease is the input of Claim.
type claimLease struct{ ID string }

// claim marks a queued lease uncertain before its sandbox is created, while
// it still wants to run, has not expired and this controller is current. It
// reports whether it did; only then may Reconcile ask the provider to
// create the sandbox, and only once. It forgets the environment.
type claim struct{ s *Service }

func (h claim) Handle(ctx context.Context, in claimLease) (bool, error) {
	res, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='uncertain',dispatched_at=now(),env='{}' WHERE id=@id AND actual='queued' AND desired='running' AND expires>now() AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=@backend)",
		cask.Args{"id": in.ID, "backend": h.s.backend})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}
