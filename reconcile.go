package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

func (s *Service) Job(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.reconcile", Schedule: tick.Every(interval), Run: s.Sweep}
}

// Sweep reconciles every lease of the backend that is not gone and not
// waiting for its next lookup, each in a Reconcile of its own, one after
// the other. It stops when ctx ends, with ctx's error and the failures so
// far, leaving the rest to the next sweep.
func (s *Service) Sweep(ctx context.Context) error {
	ids, err := s.db.List[string](ctx, "SELECT id FROM leases WHERE actual<>'gone' AND backend=@backend AND (retry_at IS NULL OR retry_at<=now()) ORDER BY expires", cask.Args{"backend": s.backend})
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if _, err := s.cmd().reconcile.Handle(ctx, reconcileLease{ID: id}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// reconcileLease is the input of Reconcile.
type reconcileLease struct{ ID string }

// reconcile moves one lease towards its desired state: it asks the
// provider, outside any transaction, and records what it learned with a
// transition, which changes the lease only if it is still in the state
// reconcile read.
type reconcile struct{ s *Service }

func (h reconcile) Handle(ctx context.Context, in reconcileLease) (struct{}, error) {
	return struct{}{}, h.step(ctx, in.ID)
}

func (h reconcile) step(ctx context.Context, id string) error {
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
		if l.Revision != s.revision && l.Desired != "gone" {
			// Only the current controller may retire superseded queued work.
			_, err := c.retire.Handle(ctx, retireLease{ID: id, Superseded: true})
			return err
		}
		if l.Desired == "gone" {
			_, err := c.retire.Handle(ctx, retireLease{ID: id})
			return err
		}
		// Persist uncertainty before dispatch. Recovery only searches, never creates again.
		claimed, err := c.claim.Handle(ctx, claimLease{ID: id})
		if err != nil || !claimed {
			return err
		}
		spec := s.c.Template
		spec.Request = l.ID
		spec.Expires = l.Expires
		created, err := p.Create(ctx, spec)
		if err != nil {
			if errors.Is(err, isle.ErrInvalid) || errors.Is(err, isle.ErrDenied) || errors.Is(err, isle.ErrUnsupported) {
				_, e := c.abandon.Handle(ctx, abandonLease{ID: id})
				return errors.Join(err, e)
			}
			return err
		}
		x = created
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
		x, err = p.Get(ctx, l.External)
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
	if x.ID == "" || x.Request != id || l.External != "" && x.ID != l.External {
		return isle.ErrUnknown
	}
	_, err = c.observe.Handle(ctx, observeLease{ID: id, Instance: x})
	return err
}

// destroy closes the lease's Crew session and deletes its sandbox, then
// releases the lease once the provider confirms the sandbox is gone.
func (h reconcile) destroy(ctx context.Context, l Lease) error {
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
	current, getErr := p.Get(ctx, l.External)
	if getErr != nil && !errors.Is(getErr, isle.ErrMissing) {
		return getErr
	}
	if getErr == nil {
		if current.ID != l.External || current.Request != l.ID {
			return isle.ErrUnknown
		}
		if err := p.Delete(ctx, l.External); err != nil && !errors.Is(err, isle.ErrMissing) {
			return err
		}
	}
	if _, err := p.Get(ctx, l.External); !errors.Is(err, isle.ErrMissing) {
		return isle.ErrUnknown
	}
	_, err := s.cmd().release.Handle(ctx, releaseLease{ID: l.ID})
	return err
}
