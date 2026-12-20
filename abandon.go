package atoll

import "context"

// abandonLease is the input of Abandon.
type abandonLease struct{ ID string }

// abandon ends a claimed lease whose sandbox the provider refused to
// create, as invalid, denied or unsupported, so that none exists.
type abandon struct{ s *Service }

func (h abandon) Handle(ctx context.Context, in abandonLease) (struct{}, error) {
	_, err := h.s.db.Conn(ctx).ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='uncertain'", in.ID)
	return struct{}{}, err
}
