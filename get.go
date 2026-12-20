package atoll

import (
	"context"
	"errors"

	"github.com/luminyra/ward/authz"
)

// Get returns the lease id of the caller of token. A lease of another
// caller, or of another backend, is authz.ErrDenied, like a missing one.
func (s *Service) Get(ctx context.Context, token, id string) (Lease, error) {
	return s.cmd().get.Handle(ctx, getLease{Token: token, ID: id})
}

// getLease is the input of Get.
type getLease struct{ Token, ID string }

func (in getLease) bearer() string { return in.Token }

type get struct{ s *Service }

func (h get) Handle(ctx context.Context, in getLease) (Lease, error) {
	g := grantOf(ctx)
	l, err := scan(h.s.db.Conn(ctx).QueryRowContext(ctx, "SELECT "+columns+" FROM leases WHERE id=$1 AND tenant=$2 AND actor=$3 AND backend=$4",
		in.ID, g.tenant, g.actor, h.s.backend))
	if errors.Is(err, errNotFound) {
		return Lease{}, authz.ErrDenied
	}
	return l, err
}
