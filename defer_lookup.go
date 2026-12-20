package atoll

import (
	"context"
	"errors"
	"log/slog"

	"github.com/luminyra/isle"
)

// ReviewThreshold is the number of unsuccessful lookups after which an
// uncertain lease is listed for review.
const ReviewThreshold = 3

// deferLookup is the input of DeferLookup: an uncertain lease as Reconcile
// read it and why the provider did not find its sandbox.
type deferLookup struct {
	Lease Lease
	Cause error
}

// postpone counts an unsuccessful lookup of an uncertain lease, records its
// reason and backs the next one off, from one second to 256. It changes the
// lease only if no other lookup was counted since Reconcile read it, and
// warns once the lease needs review.
type postpone struct{ s *Service }

func (h postpone) Handle(ctx context.Context, in deferLookup) (struct{}, error) {
	reason := "provider_unavailable"
	switch {
	case errors.Is(in.Cause, isle.ErrMissing):
		reason = "not_visible"
	case errors.Is(in.Cause, isle.ErrDenied):
		reason = "access_denied"
	}
	l := in.Lease
	res, err := h.s.db.Conn(ctx).ExecContext(ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=$2,
 retry_at=now()+interval '1 second' * (1 << least(checks,8))
 WHERE id=$1 AND actual='uncertain' AND checks=$3`, l.ID, reason, l.Checks)
	if err != nil {
		return struct{}{}, err
	}
	if n, e := res.RowsAffected(); e == nil && n == 1 && l.Checks+1 == ReviewThreshold {
		slog.WarnContext(ctx, "atoll lease requires review", slog.String("lease", l.ID), slog.String("reason", reason))
	}
	return struct{}{}, nil
}
