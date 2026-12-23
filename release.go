package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// releaseLease is the input of Release.
type releaseLease struct{ ID string }

// release marks a lease gone, which frees its slot in the quota, once the
// provider confirmed that its sandbox is gone. Only a lease asked to end is
// released. Its commands ended with it.
type release struct{ s *Service }

func (h release) Handle(ctx context.Context, in releaseLease) (struct{}, error) {
	res, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='gone',ended_at=now(),env='{}' WHERE id=@id AND desired='gone' AND actual<>'gone'", cask.Args{"id": in.ID})
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return struct{}{}, err
	}
	_, err = h.s.db.Exec(ctx, `UPDATE commands SET state=CASE state WHEN 'starting' THEN 'unknown' ELSE 'canceled' END,reason='sandbox_ended',finished_at=now()
 WHERE lease_id=@id AND state IN ('starting','running')`, cask.Args{"id": in.ID})
	return struct{}{}, err
}
