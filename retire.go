package atoll

import "context"

// retireLease is the input of Retire. Superseded retires work queued by an
// earlier revision of the template, which only the current controller may
// do; otherwise the queued lease was stopped before it started.
type retireLease struct {
	ID         string
	Superseded bool
}

// retire ends a queued lease without creating its sandbox.
type retire struct{ s *Service }

func (h retire) Handle(ctx context.Context, in retireLease) (struct{}, error) {
	db := h.s.db.Conn(ctx)
	var err error
	if in.Superseded {
		_, err = db.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='queued' AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=$2 AND revision=$3)", in.ID, h.s.backend, h.s.revision)
	} else {
		_, err = db.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='queued'", in.ID)
	}
	return struct{}{}, err
}
