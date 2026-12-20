package atoll

import "context"

// expireLease is the input of Expire.
type expireLease struct{ ID string }

// expire loads a lease for Reconcile and, once it has expired, asks for it
// to end, in the same statement.
type expire struct{ s *Service }

func (h expire) Handle(ctx context.Context, in expireLease) (Lease, error) {
	return scan(h.s.db.Conn(ctx).QueryRowContext(ctx, `UPDATE leases SET desired=CASE WHEN expires<=now() THEN 'gone' ELSE desired END WHERE id=$1 RETURNING `+columns, in.ID))
}
