package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// abandonLease is the input of Abandon.
type abandonLease struct{ ID string }

// abandon ends a claimed lease whose sandbox the provider refused to
// create, as invalid, denied or unsupported, so that none exists.
type abandon struct{ s *Service }

func (h abandon) Handle(ctx context.Context, in abandonLease) (struct{}, error) {
	_, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='gone',desired='gone',end_reason='refused',ended_at=now() WHERE id=@id AND actual='uncertain'", cask.Args{"id": in.ID})
	return struct{}{}, err
}
