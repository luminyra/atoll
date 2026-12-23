package atoll

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// LeaseFilter names leases by what is not empty: those that match all of it.
type LeaseFilter struct {
	ID string
	// Actor is the Ward ID of the user or machine that created them, and
	// Tenant is "APP/org/ORGANIZATION" or "APP/user/USER".
	Actor, Tenant string
}

func (f LeaseFilter) validate() error {
	if f.ID != "" {
		if u, err := uuid.Parse(f.ID); err != nil || u.String() != f.ID {
			return refuse(isle.ErrInvalid, "a lease's ID is a UUID, not "+f.ID)
		}
	}
	return nil
}

// where is the condition of f, with its arguments. No value of f is in it.
func (f LeaseFilter) where(backend string) (string, cask.Args) {
	sql, args := "backend=@backend AND actual<>'gone'", cask.Args{"backend": backend}
	for _, c := range []struct{ column, value string }{{"id", f.ID}, {"actor", f.Actor}, {"tenant", f.Tenant}} {
		if c.value != "" {
			sql += " AND " + c.column + "=@" + c.column
			args[c.column] = c.value
		}
	}
	return sql, args
}

// ActiveLease is a lease as operators see it.
type ActiveLease struct {
	ID       string     `json:"id"`
	Tenant   string     `json:"tenant"`
	Actor    string     `json:"actor"`
	Template string     `json:"template"`
	Version  int        `json:"version"`
	State    string     `json:"state"`
	Created  time.Time  `json:"created_at"`
	Started  *time.Time `json:"started_at"`
	Expires  time.Time  `json:"expires_at"`
	// Sandbox is the backend's ID of the sandbox, empty while there is none.
	Sandbox string `json:"sandbox"`
	// Commands is how many commands run in it, as far as atoll knows.
	Commands int `json:"running_commands"`
}

// Leases implements Operator.
func (s *Service) Leases(ctx context.Context, f LeaseFilter) ([]ActiveLease, error) {
	if err := f.validate(); err != nil {
		return nil, err
	}
	where, args := f.where(s.backend)
	rows, err := s.db.List[lease](ctx, "SELECT "+columns+" FROM leases WHERE "+where+" ORDER BY created_at, id", args)
	if err != nil {
		return nil, err
	}
	type count struct {
		LeaseID string
		N       int
	}
	counts, err := s.db.List[count](ctx, "SELECT lease_id,count(*) AS n FROM commands WHERE state IN ('starting','running') GROUP BY lease_id")
	if err != nil {
		return nil, err
	}
	running := map[string]int{}
	for _, c := range counts {
		running[c.LeaseID] = c.N
	}
	out := make([]ActiveLease, len(rows))
	for i, l := range rows {
		out[i] = ActiveLease{
			ID: l.ID, Tenant: l.Tenant, Actor: l.Actor, Template: l.Template, Version: l.Version, State: l.public().State,
			Created: l.CreatedAt, Started: l.StartedAt, Expires: l.Expires, Sandbox: l.ExternalID, Commands: running[l.ID],
		}
	}
	return out, nil
}

// StopLeases implements Operator.
func (s *Service) StopLeases(ctx context.Context, operator string, f LeaseFilter) (int, error) {
	return s.cmd().stopLeases.Handle(ctx, stopLeases{operator, f})
}

// stopLeases is the input of StopLeases.
type stopLeases struct {
	Operator string
	LeaseFilter
}

func (in stopLeases) Validate() error {
	if in.LeaseFilter == (LeaseFilter{}) {
		return refuse(isle.ErrInvalid, "name a lease, an actor or a tenant")
	}
	return in.validate()
}

// stopper asks for the leases to end and records each, in one transaction.
// The reconciler deletes the sandboxes, as it does for their owners.
type stopper struct{ s *Service }

func (h stopper) Handle(ctx context.Context, in stopLeases) (int, error) {
	where, args := in.where(h.s.backend)
	ended, err := h.s.db.List[lease](ctx, "UPDATE leases SET desired='gone',end_reason='operator' WHERE "+where+" AND desired='running' RETURNING "+columns, args)
	if err != nil {
		return 0, err
	}
	if len(ended) == 0 {
		// Those that end already are as asked. If there is none, the ID may be
		// mistyped, and whoever stops somebody's sandboxes must not take it for
		// done.
		_, err := h.s.db.Get[string](ctx, "SELECT id FROM leases WHERE "+where+" LIMIT 1", args)
		if errors.Is(err, cask.ErrNotFound) {
			return 0, refuse(isle.ErrMissing, "no active lease matches, and none was stopped: check the ID with atoll lease list")
		}
		return 0, err
	}
	for _, l := range ended {
		if err := h.s.record(ctx, in.Operator, "lease.stop", "lease", l.ID, map[string]any{"tenant": l.Tenant, "actor": l.Actor, "template": l.Template, "version": l.Version}); err != nil {
			return 0, err
		}
	}
	return len(ended), nil
}
