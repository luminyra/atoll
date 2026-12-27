package atoll

import (
	"context"
	"time"

	"github.com/luminyra/cask"
)

// Get returns the lease id of the caller of token. A lease of another
// caller, or of another backend, is ErrDenied, like a missing one.
func (s *Service) Get(ctx context.Context, token, id string) (Lease, error) {
	return s.Await(ctx, token, id, 0)
}

// Await is Get once the lease is not queued or starting any more, or wait, at
// most 30 seconds, is over.
func (s *Service) Await(ctx context.Context, token, id string, wait time.Duration) (Lease, error) {
	return s.cmd().get.Handle(ctx, getLease{Token: token, ID: id, Wait: wait})
}

// getLease is the input of Get.
type getLease struct {
	Token, ID string
	Wait      time.Duration
}

func (in getLease) bearer() string { return in.Token }

type get struct{ s *Service }

func (h get) Handle(ctx context.Context, in getLease) (Lease, error) {
	deadline := time.Now().Add(min(in.Wait, maxWait))
	for pause := 100 * time.Millisecond; ; pause = min(pause*3/2, time.Second) {
		// Asked for before the state, or its end could be missed.
		done := h.s.dispatched(in.ID)
		l, err := h.s.own(ctx, in.ID)
		out := l.public()
		left := time.Until(deadline)
		if err != nil || out.State != "queued" && out.State != "starting" || left <= 0 {
			return out, err
		}
		select {
		case <-ctx.Done():
			return Lease{}, ctx.Err()
		case <-done:
		case <-time.After(min(pause, left)):
		}
	}
}

// maxList is how many leases, or commands of one, a list returns: the latest.
const maxList = 100

// List returns the latest leases of the caller of token, ended ones too.
func (s *Service) List(ctx context.Context, token string) ([]Lease, error) {
	return s.cmd().list.Handle(ctx, listLeases{Token: token})
}

// listLeases is the input of List.
type listLeases struct {
	Token  string
	Active bool
}

func (in listLeases) bearer() string { return in.Token }

type list struct{ s *Service }

func (h list) Handle(ctx context.Context, in listLeases) ([]Lease, error) {
	c := callerOf(ctx)
	query := "SELECT " + columns + " FROM leases WHERE tenant=@tenant AND actor=@actor AND backend=@backend"
	// Filter before applying the limit. Ended jobs must not hide long-lived
	// workspaces from the caller's resource overview.
	if in.Active {
		query += " AND actual <> 'gone'"
	}
	rows, err := h.s.db.List[lease](ctx, query+" ORDER BY created_at DESC, id LIMIT @limit",
		cask.Args{"tenant": c.tenant(), "actor": c.ID, "backend": h.s.backend, "limit": maxList})
	out := make([]Lease, len(rows))
	for i, l := range rows {
		out[i] = l.public()
	}
	return out, err
}
