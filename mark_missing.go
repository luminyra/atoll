package atoll

import "context"

// markMissing is the input of MarkMissing.
type markMissing struct{ ID string }

// missing asks for a lease to end because the provider no longer has its
// sandbox.
type missing struct{ s *Service }

func (h missing) Handle(ctx context.Context, in markMissing) (struct{}, error) {
	_, err := h.s.db.Conn(ctx).ExecContext(ctx, "UPDATE leases SET desired='gone' WHERE id=$1", in.ID)
	return struct{}{}, err
}
