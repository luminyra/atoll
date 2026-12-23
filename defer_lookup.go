package atoll

import (
	"context"
	"errors"
	"log/slog"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// ReviewThreshold is the number of unsuccessful lookups after which an
// uncertain lease is listed for review.
const ReviewThreshold = 3

// absentAfter is how long after a lease expired, in seconds, its sandbox
// counts as gone when lookups in a row, this one included, found none. The
// provider deletes sandboxes at their expiry by itself; the time allows for
// a creation that was still under way.
const absentAfter = 600

// deferLookup is the input of DeferLookup: an uncertain lease as Reconcile
// read it and why the provider did not find its sandbox.
type deferLookup struct {
	Lease lease
	Cause error
}

// postpone counts an unsuccessful lookup of an uncertain lease, records its
// reason and backs the next one off, from one second to 256. It changes the
// lease only if no other lookup was counted since Reconcile read it, and
// warns once the lease needs review. A lease long expired whose sandbox the
// provider keeps answering it does not have ends here, which the audit trail
// records; a provider that cannot be asked, or refuses, proves nothing.
type postpone struct{ s *Service }

func (h postpone) Handle(ctx context.Context, in deferLookup) (struct{}, error) {
	reason, l := "provider_unavailable", in.Lease
	switch {
	case errors.Is(in.Cause, isle.ErrMissing):
		reason = "not_visible"
	case errors.Is(in.Cause, isle.ErrDenied):
		reason = "access_denied"
	}
	absent, err := h.s.db.Get[bool](ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=@reason,
 absent=CASE WHEN @reason='not_visible' THEN absent+1 ELSE 0 END,
 retry_at=now()+interval '1 second' * (1 << least(checks,8))
 WHERE id=@id AND actual='uncertain' AND checks=@checks
 RETURNING absent>=@threshold AND external_id='' AND expires<now()-@after*interval '1 second'`,
		cask.Args{"id": l.ID, "reason": reason, "checks": l.Checks, "threshold": ReviewThreshold, "after": absentAfter})
	if errors.Is(err, cask.ErrNotFound) {
		return struct{}{}, nil
	}
	if err != nil {
		return struct{}{}, err
	}
	if !absent {
		if l.Checks+1 == ReviewThreshold {
			slog.WarnContext(ctx, "atoll lease requires review", slog.String("lease", l.ID), slog.String("reason", reason))
		}
		return struct{}{}, nil
	}
	if _, err := h.s.db.Exec(ctx, "UPDATE leases SET actual='gone',end_reason='absent',desired='gone',ended_at=now(),retry_at=NULL WHERE id=@id", cask.Args{"id": l.ID}); err != nil {
		return struct{}{}, err
	}
	slog.WarnContext(ctx, "atoll releases a lease whose sandbox was never found", slog.String("lease", l.ID))
	return struct{}{}, h.s.record(ctx, "", "lease.release_absent", "lease", l.ID, map[string]any{"checks": l.Checks + 1, "absent": l.Absent + 1})
}
