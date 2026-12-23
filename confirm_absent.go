package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// confirmAbsent is the input of ConfirmAbsent, as ResolveAbsent checked it.
type confirmAbsent resolveAbsent

// confirm releases an eligible lease and records who resolved it, on what
// evidence, in lease_resolutions, in one transaction: the quota is freed
// only with its audit row.
type confirm struct{ s *Service }

func (h confirm) Handle(ctx context.Context, in confirmAbsent) (struct{}, error) {
	args := cask.Args{"id": in.ID, "backend": h.s.backend, "checks": in.Checks}
	res, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='gone',desired='gone',end_reason='absent',ended_at=now(),retry_at=NULL WHERE "+eligible, args)
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return struct{}{}, ErrStale
	}
	if _, err = h.s.db.Exec(ctx, "INSERT INTO lease_resolutions(lease_id,operator_id,evidence_ref,checks) VALUES(@id,@operator,@evidence,@checks)",
		cask.Args{"id": in.ID, "operator": in.Operator, "evidence": in.Evidence, "checks": in.Checks}); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.record(ctx, in.Operator, "lease.resolve_absent", "lease", in.ID, map[string]any{"evidence": in.Evidence, "checks": in.Checks})
}
