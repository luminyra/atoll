package atoll

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/conc"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

// Job reconciles the leases every interval.
func (s *Service) Job(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.reconcile", Schedule: tick.Every(interval), Run: s.Sweep}
}

// leaseTimeout bounds the work on one lease in a sweep.
const leaseTimeout = 2 * time.Minute

// Sweep reconciles every lease of the backend that is not gone and is due,
// each in a Reconcile of its own, up to Config.Parallel at a time, so that
// one slow answer does not hold up the rest. It stops when ctx ends, with
// ctx's error and the failures so far, leaving the rest to the next sweep.
func (s *Service) Sweep(ctx context.Context) error {
	ids, err := s.db.List[string](ctx, `SELECT id FROM leases WHERE actual<>'gone' AND backend=@backend
 AND (retry_at IS NULL OR retry_at<=now() OR actual<>'uncertain' AND (desired='gone' OR expires<=now())) ORDER BY expires`, cask.Args{"backend": s.backend})
	if err != nil {
		return err
	}
	return s.each(ctx, ids, func(ctx context.Context, id string) error {
		_, err := s.cmd().reconcile.Handle(ctx, reconcileLease{ID: id})
		return err
	})
}

// each calls fn for every item, some at a time, and joins the failures.
func (s *Service) each[T any](ctx context.Context, items []T, fn func(context.Context, T) error) error {
	var mu sync.Mutex
	var failures []error
	err := conc.Parallel{Limit: s.c.Parallel}.ForEach(ctx, items, func(ctx context.Context, item T) error {
		ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
		defer cancel()
		if err := fn(ctx, item); err != nil {
			mu.Lock()
			failures = append(failures, err)
			mu.Unlock()
		}
		return nil
	})
	return errors.Join(append(failures, err)...)
}

// reconcileLease is the input of Reconcile.
type reconcileLease struct {
	ID string
	// Patient waits a moment for a new sandbox to be fit for use, instead of
	// leaving it to the next sweep.
	Patient bool
}

// reconcile moves one lease towards its desired state: it asks the
// provider, outside any transaction, and records what it learned with a
// transition, which changes the lease only if it is still in the state
// reconcile read.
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
		return ErrStale
	}
	p := s.c.Provider
	var x isle.Instance
	switch l.Actual {
	case "queued":
		if l.Desired == "gone" {
			_, err := c.retire.Handle(ctx, retireLease{ID: id})
			return err
		}
		// The backend may have changed since the lease was admitted.
		if err := s.open(ctx); err != nil {
			return err
		}
		v, err := s.versionOf(ctx, l)
		if err != nil {
			return err
		}
		// Persist uncertainty before dispatch. Recovery only searches, never creates again.
		claimed, err := c.claim.Handle(ctx, claimLease{ID: id})
		if err != nil || !claimed {
			return err
		}
		// They were there when the lease was admitted. If not now, the sandbox
		// is refused.
		credentials, err := s.credentials(v.Credentials.V)
		if err != nil {
			_, e := c.abandon.Handle(ctx, abandonLease{ID: id})
			return errors.Join(err, e)
		}
		spec := s.spec(v, credentials)
		spec.Request, spec.Env, spec.Expires = l.ID, l.Env.V, l.Expires
		x, err = p.Create(ctx, spec)
		if err != nil {
			if errors.Is(err, isle.ErrInvalid) || errors.Is(err, isle.ErrDenied) || errors.Is(err, isle.ErrUnsupported) {
				_, e := c.abandon.Handle(ctx, abandonLease{ID: id})
				return errors.Join(err, e)
			}
			return err
		}
	case "uncertain":
		x, err = p.FindByRequest(ctx, l.ID)
		if err == nil && (x.ID == "" || x.Request != l.ID) {
			err = isle.ErrUnknown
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
		if errors.Is(err, isle.ErrMissing) {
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
		return isle.ErrUnknown
	}
	return h.admit(ctx, l, x, patient)
}

// admit records what the provider said of a sandbox, and puts one that runs
// into use once its network policy is confirmed and it answers.
func (h reconcile) admit(ctx context.Context, l lease, x isle.Instance, patient bool) error {
	s, c := h.s, h.s.cmd()
	var unfit error
	if x.State == isle.StateRunning {
		v, err := s.versionOf(ctx, l)
		if err != nil {
			return err
		}
		unfit = s.c.Provider.CheckEgress(ctx, x.ID, s.egress(v))
		for until := time.Now().Add(patience); patient && unfit != nil && time.Now().Before(until) && ctx.Err() == nil; time.Sleep(askAgain) {
			unfit = s.c.Provider.CheckEgress(ctx, x.ID, s.egress(v))
		}
	}
	ready, reason := x.State == isle.StateRunning && unfit == nil, "network_unenforced"
	if ready && l.StartedAt == nil {
		// It takes no commands or files for a moment after it runs.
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
	if ready && l.StartedAt == nil && s.c.Started != nil {
		s.c.Started(time.Since(l.CreatedAt))
	}
	return nil
}

// A patient admit asks a new sandbox every askAgain, for as long as patience.
const askAgain, patience = 10 * time.Millisecond, 5 * time.Second

// destroy closes the lease's Crew session and deletes its sandbox, then
// releases the lease once the provider confirms the sandbox is gone.
func (h reconcile) destroy(ctx context.Context, l lease) error {
	s := h.s
	if l.Generation > 0 {
		if s.c.Crew == nil {
			return ErrStale
		}
		if err := s.c.Crew.Close(ctx, crew.Session{Executor: l.ID, Generation: l.Generation}, "lease ended"); err != nil {
			return err
		}
	}
	p := s.c.Provider
	current, getErr := p.Get(ctx, l.ExternalID)
	if getErr != nil && !errors.Is(getErr, isle.ErrMissing) {
		return getErr
	}
	if getErr == nil {
		if current.ID != l.ExternalID || current.Request != l.ID {
			return isle.ErrUnknown
		}
		if err := p.Delete(ctx, l.ExternalID); err != nil && !errors.Is(err, isle.ErrMissing) {
			return err
		}
	}
	if _, err := p.Get(ctx, l.ExternalID); !errors.Is(err, isle.ErrMissing) {
		return isle.ErrUnknown
	}
	_, err := s.cmd().release.Handle(ctx, releaseLease{ID: l.ID})
	return err
}
