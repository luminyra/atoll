package sandboxes

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

const askAgain, patience = 10 * time.Millisecond, 5 * time.Second

// Sweep reconciles every due active lease of the backend in parallel.
func (s *Service) Sweep(ctx context.Context) error {
	ids, err := s.c.Store.ListDueLeases(ctx, s.backend)
	if err != nil {
		return err
	}
	return s.each(ctx, len(ids), func(ctx context.Context, i int) error {
		_, err := s.cmd().reconcile.Handle(ctx, reconcileLease{ID: ids[i]})
		return err
	})
}

type reconcileLease struct {
	ID      string
	Patient bool
}

type reconcile struct{ s *Service }

func (h reconcile) Handle(ctx context.Context, in reconcileLease) (struct{}, error) {
	return struct{}{}, h.step(ctx, in.ID, in.Patient)
}

func (h reconcile) step(ctx context.Context, id string, patient bool) error {
	s, c := h.s, h.s.cmd()
	l, err := c.expire.Handle(ctx, expireLease{ID: id})
	if err != nil || l.Actual == "gone" {
		return err
	}
	if l.Backend != s.backend {
		return sandbox.ErrStale
	}
	p := s.c.Provider
	var x sandbox.Instance
	switch l.Actual {
	case "queued":
		if l.Desired == "gone" {
			_, err := c.retire.Handle(ctx, retireLease{ID: id})
			return err
		}
		if err := s.open(ctx); err != nil {
			return err
		}
		v, err := s.c.Store.GetTemplateVersion(ctx, l.Template, l.Version)
		if err != nil {
			return err
		}
		claimed, err := c.claim.Handle(ctx, claimLease{ID: id})
		if err != nil || !claimed {
			return err
		}
		credentials, err := s.credentials(v.Credentials)
		if err != nil {
			_, e := c.abandon.Handle(ctx, abandonLease{ID: id})
			return errors.Join(err, e)
		}
		spec := s.spec(v, credentials)
		spec.Request, spec.Env, spec.Expires = l.ID, l.Env, l.Expires
		x, err = p.Create(ctx, spec)
		if err != nil {
			if errors.Is(err, sandbox.ErrUnknown) {
				return err
			}
			if errors.Is(err, sandbox.ErrInvalid) || errors.Is(err, sandbox.ErrDenied) || errors.Is(err, sandbox.ErrUnsupported) {
				_, e := c.abandon.Handle(ctx, abandonLease{ID: id})
				return errors.Join(err, e)
			}
			return err
		}
	case "uncertain":
		x, err = p.FindByRequest(ctx, l.ID)
		if err == nil && (x.ID == "" || x.Request != l.ID) {
			err = sandbox.ErrUnknown
		}
		if err != nil {
			_, e := c.deferLookup.Handle(ctx, deferLookup{Lease: l, Cause: err})
			return errors.Join(err, e)
		}
	default:
		if l.Desired == "gone" {
			return h.destroy(ctx, l)
		}
		x, err = p.Get(ctx, l.ExternalID)
		if errors.Is(err, sandbox.ErrMissing) {
			if _, err := c.markMissing.Handle(ctx, markMissing{ID: id}); err != nil {
				return err
			}
			return h.destroy(ctx, l)
		}
		if err != nil {
			return err
		}
	}
	if x.ID == "" || x.Request != id || l.ExternalID != "" && x.ID != l.ExternalID {
		return sandbox.ErrUnknown
	}
	return h.admit(ctx, l, x, patient)
}

func (h reconcile) admit(ctx context.Context, l sandbox.LeaseRecord, x sandbox.Instance, patient bool) error {
	s, c := h.s, h.s.cmd()
	var unfit error
	if x.State == sandbox.StateRunning {
		v, err := s.c.Store.GetTemplateVersion(ctx, l.Template, l.Version)
		if err != nil {
			return err
		}
		unfit = s.c.Provider.CheckEgress(ctx, x.ID, s.egress(v))
		for until := time.Now().Add(patience); patient && unfit != nil && time.Now().Before(until) && ctx.Err() == nil; time.Sleep(askAgain) {
			unfit = s.c.Provider.CheckEgress(ctx, x.ID, s.egress(v))
		}
	}
	ready, reason := x.State == sandbox.StateRunning && unfit == nil, "network_unenforced"
	if ready && l.StartedAt == nil {
		_, unfit = s.c.Provider.List(ctx, x.ID, "/")
		for until := time.Now().Add(patience); patient && unfit != nil && time.Now().Before(until) && ctx.Err() == nil; time.Sleep(askAgain) {
			_, unfit = s.c.Provider.List(ctx, x.ID, "/")
		}
		if unfit != nil {
			ready, reason = false, "unreachable"
		}
	}
	if _, err := c.observe.Handle(ctx, observeLease{ID: l.ID, Instance: x, Enforced: ready}); err != nil {
		return err
	}
	if unfit != nil {
		_, err := c.distrust.Handle(ctx, distrustLease{Lease: l, Reason: reason, Cause: unfit})
		return err
	}
	if ready && l.StartedAt == nil && s.c.Observer.Started != nil {
		s.c.Observer.Started(time.Since(l.CreatedAt))
	}
	return nil
}

func (h reconcile) destroy(ctx context.Context, l sandbox.LeaseRecord) error {
	s := h.s
	if l.Generation > 0 {
		if s.c.Sessions == nil {
			return sandbox.ErrStale
		}
		if err := s.c.Sessions.Close(ctx, sandbox.Session{Executor: l.ID, Generation: l.Generation}, "lease ended"); err != nil {
			return err
		}
	}
	p := s.c.Provider
	current, getErr := p.Get(ctx, l.ExternalID)
	if getErr != nil && !errors.Is(getErr, sandbox.ErrMissing) {
		return getErr
	}
	if getErr == nil {
		if current.ID != l.ExternalID || current.Request != l.ID {
			return sandbox.ErrUnknown
		}
		if err := p.Delete(ctx, l.ExternalID); err != nil && !errors.Is(err, sandbox.ErrMissing) {
			return err
		}
	}
	if _, err := p.Get(ctx, l.ExternalID); !errors.Is(err, sandbox.ErrMissing) {
		return sandbox.ErrUnknown
	}
	_, err := s.cmd().release.Handle(ctx, releaseLease{ID: l.ID})
	return err
}

// Transitions.

type expireLease struct{ ID string }
type expire struct{ s *Service }

func (h expire) Handle(ctx context.Context, in expireLease) (sandbox.LeaseRecord, error) {
	return h.s.c.Store.ExpireLease(ctx, in.ID)
}

type retireLease struct{ ID string }
type retire struct{ s *Service }

func (h retire) Handle(ctx context.Context, in retireLease) (struct{}, error) {
	return struct{}{}, h.s.c.Store.RetireLease(ctx, in.ID)
}

type claimLease struct{ ID string }
type claim struct{ s *Service }

func (h claim) Handle(ctx context.Context, in claimLease) (bool, error) {
	return h.s.c.Store.ClaimLease(ctx, in.ID, h.s.backend)
}

type abandonLease struct{ ID string }
type abandon struct{ s *Service }

func (h abandon) Handle(ctx context.Context, in abandonLease) (struct{}, error) {
	return struct{}{}, h.s.c.Store.AbandonLease(ctx, in.ID)
}

type observeLease struct {
	ID       string
	Instance sandbox.Instance
	Enforced bool
}
type observe struct{ s *Service }

func (h observe) Handle(ctx context.Context, in observeLease) (struct{}, error) {
	return struct{}{}, h.s.c.Store.ObserveLease(ctx, in.ID, in.Instance, in.Enforced, sandbox.PollEvery)
}

type distrustLease struct {
	Lease  sandbox.LeaseRecord
	Reason string
	Cause  error
}
type distrust struct{ s *Service }

func (h distrust) Handle(ctx context.Context, in distrustLease) (struct{}, error) {
	grace := sandbox.GraceStarting
	if in.Lease.StartedAt != nil {
		grace = sandbox.GraceRunning
	}
	ended, err := h.s.c.Store.DistrustLease(ctx, in.Lease.ID, in.Reason, grace)
	if err == nil && !ended && in.Lease.StartedAt != nil {
		slog.WarnContext(ctx, "atoll holds a sandbox until its network policy is confirmed", slog.String("lease", in.Lease.ID), slog.Any("error", in.Cause))
	}
	if err == nil && ended {
		slog.ErrorContext(ctx, "atoll deletes a sandbox that is not fit for use", slog.String("lease", in.Lease.ID), slog.String("reason", in.Reason), slog.Any("error", in.Cause))
	}
	return struct{}{}, err
}

type deferLookup struct {
	Lease sandbox.LeaseRecord
	Cause error
}
type postpone struct{ s *Service }

func (h postpone) Handle(ctx context.Context, in deferLookup) (struct{}, error) {
	reason, l := "provider_unavailable", in.Lease
	switch {
	case errors.Is(in.Cause, sandbox.ErrMissing):
		reason = "not_visible"
	case errors.Is(in.Cause, sandbox.ErrDenied):
		reason = "access_denied"
	}
	updated, absent, err := h.s.c.Store.DeferLeaseLookup(ctx, l.ID, reason, l.Checks, sandbox.ReviewThreshold, sandbox.AbsentAfter)
	if err != nil || !updated {
		return struct{}{}, err
	}
	if !absent {
		if l.Checks+1 == sandbox.ReviewThreshold {
			slog.WarnContext(ctx, "atoll lease requires review", slog.String("lease", l.ID), slog.String("reason", reason))
		}
		return struct{}{}, nil
	}
	if err := h.s.c.Store.MarkLeaseAbsent(ctx, l.ID); err != nil {
		return struct{}{}, err
	}
	slog.WarnContext(ctx, "atoll releases a lease whose sandbox was never found", slog.String("lease", l.ID))
	return struct{}{}, h.s.record(ctx, "", "lease.release_absent", "lease", l.ID, map[string]any{
		"checks": l.Checks + 1, "absent": l.Absent + 1,
	})
}

type markMissing struct{ ID string }
type missing struct{ s *Service }

func (h missing) Handle(ctx context.Context, in markMissing) (struct{}, error) {
	return struct{}{}, h.s.c.Store.MarkLeaseMissing(ctx, in.ID)
}

type releaseLease struct{ ID string }
type release struct{ s *Service }

func (h release) Handle(ctx context.Context, in releaseLease) (struct{}, error) {
	return struct{}{}, h.s.c.Store.ReleaseLease(ctx, in.ID)
}

// ResolveAbsent confirms an uncertain lease's sandbox is gone with operator evidence.
func (s *Service) ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error {
	_, err := s.cmd().resolveAbsent.Handle(ctx, resolveAbsent{ID: id, Checks: checks, Operator: operator, Evidence: evidence})
	return err
}

type resolveAbsent struct {
	ID                 string
	Checks             int
	Operator, Evidence string
}

func (in resolveAbsent) Validate() error {
	if strings.TrimSpace(in.Operator) == "" || strings.TrimSpace(in.Evidence) == "" ||
		len(in.Operator) > 128 || len(in.Evidence) > 256 || in.Checks < sandbox.ReviewThreshold {
		return sandbox.ErrInvalid
	}
	return nil
}

type resolve struct{ s *Service }

func (h resolve) Handle(ctx context.Context, in resolveAbsent) (struct{}, error) {
	ok, err := h.s.c.Store.IsLeaseEligibleAbsent(ctx, in.ID, h.s.backend, in.Checks)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.ErrStale
	}
	if _, err := h.s.c.Provider.FindByRequest(ctx, in.ID); !errors.Is(err, sandbox.ErrMissing) {
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, sandbox.ErrStale
	}
	return h.s.cmd().confirmAbsent.Handle(ctx, confirmAbsent(in))
}

type confirmAbsent resolveAbsent
type confirm struct{ s *Service }

func (h confirm) Handle(ctx context.Context, in confirmAbsent) (struct{}, error) {
	ok, err := h.s.c.Store.ConfirmLeaseAbsent(ctx, in.ID, h.s.backend, in.Checks, in.Operator, in.Evidence)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.ErrStale
	}
	return struct{}{}, h.s.record(ctx, in.Operator, "lease.resolve_absent", "lease", in.ID, map[string]any{
		"evidence": in.Evidence, "checks": in.Checks,
	})
}
