package sandboxes

import (
	"context"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Stop asks for the caller's lease id to end.
func (s *Service) Stop(ctx context.Context, token, id string) error {
	_, err := s.cmd().stop.Handle(ctx, stopLease{Token: token, ID: id})
	return err
}

type stopLease struct{ Token, ID string }

func (in stopLease) Bearer() string { return in.Token }

type stop struct{ s *Service }

func (h stop) Handle(ctx context.Context, in stopLease) (struct{}, error) {
	ok, err := h.s.c.Store.StopCallerLease(ctx, in.ID, callerOf(ctx), h.s.backend)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.ErrDenied
	}
	return struct{}{}, nil
}

// StopLeases ends active leases matching f (operator write).
func (s *Service) StopLeases(ctx context.Context, operator string, f sandbox.LeaseFilter) (int, error) {
	return s.cmd().stopLeases.Handle(ctx, stopLeases{Operator: operator, LeaseFilter: f})
}

type stopLeases struct {
	Operator string
	sandbox.LeaseFilter
}

func (in stopLeases) Validate() error {
	if in.LeaseFilter == (sandbox.LeaseFilter{}) {
		return sandbox.Refuse(sandbox.ErrInvalid, "name a lease, an actor or a tenant")
	}
	return in.LeaseFilter.Validate()
}

type stopper struct{ s *Service }

func (h stopper) Handle(ctx context.Context, in stopLeases) (int, error) {
	ended, anyMatching, err := h.s.c.Store.StopFilteredLeases(ctx, h.s.backend, in.LeaseFilter)
	if err != nil {
		return 0, err
	}
	if len(ended) == 0 {
		if !anyMatching {
			return 0, sandbox.Refuse(sandbox.ErrMissing, "no active lease matches, and none was stopped: check the ID with atoll lease list")
		}
		return 0, nil
	}
	for _, l := range ended {
		if err := h.s.record(ctx, in.Operator, "lease.stop", "lease", l.ID, map[string]any{
			"tenant": l.Tenant, "actor": l.Actor, "template": l.Template, "version": l.Version,
		}); err != nil {
			return 0, err
		}
	}
	return len(ended), nil
}
