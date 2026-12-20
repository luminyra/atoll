package atoll

import (
	"context"

	"github.com/luminyra/isle"
)

// observeLease is the input of Observe: the lease and its sandbox as the
// provider reports it.
type observeLease struct {
	ID       string
	Instance isle.Instance
}

// observe records the state of a lease's sandbox and adopts its ID. A
// sandbox that failed or stopped ends the lease.
type observe struct{ s *Service }

func (h observe) Handle(ctx context.Context, in observeLease) (struct{}, error) {
	state := "starting"
	switch in.Instance.State {
	case isle.StateRunning:
		state = "running"
	case isle.StateFailed, isle.StateTerminated, isle.StateStopped:
		state = "failed"
	}
	_, err := h.s.db.Conn(ctx).ExecContext(ctx, `UPDATE leases SET actual=$2,external_id=$3,retry_at=NULL,failure='',desired=CASE WHEN $2='failed' THEN 'gone' ELSE desired END WHERE id=$1 AND actual<>'gone' AND (external_id='' OR external_id=$3)`, in.ID, state, in.Instance.ID)
	return struct{}{}, err
}
