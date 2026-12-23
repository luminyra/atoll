package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// markMissing is the input of MarkMissing.
type markMissing struct{ ID string }

// missing asks for a lease to end because the provider no longer has its
// sandbox.
type missing struct{ s *Service }

func (h missing) Handle(ctx context.Context, in markMissing) (struct{}, error) {
	_, err := h.s.db.Exec(ctx, "UPDATE leases SET end_reason=CASE WHEN desired='running' THEN 'missing' ELSE end_reason END,desired='gone' WHERE id=@id", cask.Args{"id": in.ID})
	return struct{}{}, err
}
