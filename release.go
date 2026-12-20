package atoll

import "context"

// releaseLease is the input of Release.
type releaseLease struct{ ID string }

// release marks a lease gone, which frees its slot in the quota, once the
// provider confirmed that its sandbox is gone. Only a lease asked to end is
// released.
type release struct{ s *Service }

func (h release) Handle(ctx context.Context, in releaseLease) (struct{}, error) {
	_, err := h.s.db.Conn(ctx).ExecContext(ctx, "UPDATE leases SET actual='gone' WHERE id=$1 AND desired='gone'", in.ID)
	return struct{}{}, err
}
