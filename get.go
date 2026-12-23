package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// Get returns the lease id of the caller of token. A lease of another
// caller, or of another backend, is ErrDenied, like a missing one.
func (s *Service) Get(ctx context.Context, token, id string) (Lease, error) {
	return s.cmd().get.Handle(ctx, getLease{Token: token, ID: id})
}

// getLease is the input of Get.
type getLease struct{ Token, ID string }

func (in getLease) bearer() string { return in.Token }

type get struct{ s *Service }

func (h get) Handle(ctx context.Context, in getLease) (Lease, error) {
	l, err := h.s.own(ctx, in.ID)
	return l.public(), err
}

// maxList is how many leases, or commands of one, a list returns: the latest.
const maxList = 100

// List returns the latest leases of the caller of token, ended ones too.
func (s *Service) List(ctx context.Context, token string) ([]Lease, error) {
	return s.cmd().list.Handle(ctx, listLeases{Token: token})
}

// listLeases is the input of List.
type listLeases struct{ Token string }

func (in listLeases) bearer() string { return in.Token }

type list struct{ s *Service }

func (h list) Handle(ctx context.Context, _ listLeases) ([]Lease, error) {
	c := callerOf(ctx)
	rows, err := h.s.db.List[lease](ctx, "SELECT "+columns+" FROM leases WHERE tenant=@tenant AND actor=@actor AND backend=@backend ORDER BY created_at DESC, id LIMIT @limit",
		cask.Args{"tenant": c.tenant(), "actor": c.ID, "backend": h.s.backend, "limit": maxList})
	out := make([]Lease, len(rows))
	for i, l := range rows {
		out[i] = l.public()
	}
	return out, err
}
