package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// retireLease is the input of Retire.
type retireLease struct{ ID string }

// retire ends a queued lease that was asked to end before its sandbox was
// created.
type retire struct{ s *Service }

func (h retire) Handle(ctx context.Context, in retireLease) (struct{}, error) {
	_, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='gone',ended_at=now(),env='{}' WHERE id=@id AND actual='queued' AND desired='gone'", cask.Args{"id": in.ID})
	return struct{}{}, err
}
