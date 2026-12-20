package atoll

import "context"

// claimLease is the input of Claim.
type claimLease struct{ ID string }

// claim marks a queued lease uncertain before its sandbox is created, while
// it still wants to run, has not expired and this controller is current. It
// reports whether it did; only then may Reconcile ask the provider to
// create the sandbox, and only once.
type claim struct{ s *Service }

func (h claim) Handle(ctx context.Context, in claimLease) (bool, error) {
	res, err := h.s.db.Conn(ctx).ExecContext(ctx, "UPDATE leases SET actual='uncertain' WHERE id=$1 AND actual='queued' AND desired='running' AND expires>now() AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=$2 AND revision=$3)", in.ID, h.s.backend, h.s.revision)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}
