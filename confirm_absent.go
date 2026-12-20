package atoll

import "context"

// confirmAbsent is the input of ConfirmAbsent, as ResolveAbsent checked it.
type confirmAbsent resolveAbsent

// confirm releases an eligible lease and records who resolved it, on what
// evidence, in lease_resolutions, in one transaction: the quota is freed
// only with its audit row.
type confirm struct{ s *Service }

func (h confirm) Handle(ctx context.Context, in confirmAbsent) (struct{}, error) {
	tx := h.s.db.Conn(ctx)
	res, err := tx.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone',retry_at=NULL WHERE "+eligible, in.ID, h.s.backend, in.Checks)
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return struct{}{}, ErrStale
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO lease_resolutions(lease_id,operator_id,evidence_ref,checks) VALUES($1,$2,$3,$4)", in.ID, in.Operator, in.Evidence, in.Checks)
	return struct{}{}, err
}
