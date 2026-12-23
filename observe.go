package atoll

import (
	"context"
	"log/slog"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// pollEvery is how often the reconciler looks at a sandbox that runs, in
// seconds. A stop or an expiry does not wait for it.
const pollEvery = 30

// observeLease is the input of Observe: the lease and its sandbox as the
// provider reports it. Enforced says that the sandbox runs under its network
// policy.
type observeLease struct {
	ID       string
	Instance isle.Instance
	Enforced bool
}

// observe records the state of a lease's sandbox and adopts its ID. A
// sandbox that failed or stopped ends the lease. One that runs without a
// confirmed network policy counts as starting: nobody can use it.
type observe struct{ s *Service }

func (h observe) Handle(ctx context.Context, in observeLease) (struct{}, error) {
	args := cask.Args{"id": in.ID, "external": in.Instance.ID, "poll": pollEvery}
	// Lookups of a lease without a known sandbox count on their own.
	set := "actual='starting',retry_at=NULL,checks=CASE WHEN actual='uncertain' THEN 0 ELSE checks END,absent=0"
	switch in.Instance.State {
	case isle.StateRunning:
		if in.Enforced {
			set = "actual='running',started_at=coalesce(started_at,now()),checks=0,failure='',retry_at=now()+@poll*interval '1 second'"
		}
	case isle.StateFailed, isle.StateTerminated, isle.StateStopped:
		set = "actual='failed',retry_at=NULL,end_reason=CASE WHEN desired='running' THEN 'failed' ELSE end_reason END,desired='gone'"
	}
	_, err := h.s.db.Exec(ctx, "UPDATE leases SET external_id=@external,"+set+" WHERE id=@id AND actual<>'gone' AND external_id IN ('',@external)", args)
	return struct{}{}, err
}

// How many checks may fail in a row before the sandbox is deleted: the policy
// and the sandbox's agent take a moment at first.
const (
	graceStarting = 15
	graceRunning  = 3
)

// distrustLease is the input of Distrust: a lease as Reconcile read it, and
// why it is not fit for use: network_unenforced or unreachable.
type distrustLease struct {
	Lease  lease
	Reason string
	Cause  error
}

// distrust counts a failed check of a sandbox, and asks for the
// lease to end after a few. The sandbox is out of use from the first.
type distrust struct{ s *Service }

func (h distrust) Handle(ctx context.Context, in distrustLease) (struct{}, error) {
	grace := graceStarting
	if in.Lease.StartedAt != nil {
		grace = graceRunning
	}
	ended, err := h.s.db.Get[bool](ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=@reason,retry_at=now()+interval '1 second',
 end_reason=CASE WHEN checks+1>=@grace AND desired='running' THEN @reason ELSE end_reason END,
 desired=CASE WHEN checks+1>=@grace THEN 'gone' ELSE desired END
 WHERE id=@id AND actual<>'gone' RETURNING desired='gone'`, cask.Args{"id": in.Lease.ID, "reason": in.Reason, "grace": grace})
	if err == nil && !ended && in.Lease.StartedAt != nil {
		slog.WarnContext(ctx, "atoll holds a sandbox until its network policy is confirmed", slog.String("lease", in.Lease.ID), slog.Any("error", in.Cause))
	}
	if err == nil && ended {
		slog.ErrorContext(ctx, "atoll deletes a sandbox that is not fit for use", slog.String("lease", in.Lease.ID), slog.String("reason", in.Reason), slog.Any("error", in.Cause))
	}
	return struct{}{}, err
}
