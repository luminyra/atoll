package atoll

import (
	"context"
	"errors"
	"strings"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// ResolveAbsent requires an authenticated operator and independent evidence
// that no creation is in flight. It is intentionally outside the tenant API.
func (s *Service) ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error {
	_, err := s.cmd().resolveAbsent.Handle(ctx, resolveAbsent{ID: id, Checks: checks, Operator: operator, Evidence: evidence})
	return err
}

// resolveAbsent is the input of ResolveAbsent: the lease, the number of
// checks the operator reviewed, the operator's database login and a
// reference to the evidence.
type resolveAbsent struct {
	ID                 string
	Checks             int
	Operator, Evidence string
}

func (in resolveAbsent) Validate() error {
	if strings.TrimSpace(in.Operator) == "" || strings.TrimSpace(in.Evidence) == "" || len(in.Operator) > 128 || len(in.Evidence) > 256 || in.Checks < ReviewThreshold {
		return isle.ErrInvalid
	}
	return nil
}

// eligible matches an expired uncertain lease without a sandbox whose last
// lookup found nothing, with the reviewed number of checks.
const eligible = `id=@id AND backend=@backend AND checks=@checks AND actual='uncertain' AND failure='not_visible' AND expires<=now() AND external_id=''`

// resolve checks that the lease is eligible and that a fresh lookup still
// finds no sandbox, outside any transaction, then confirms the absence.
type resolve struct{ s *Service }

func (h resolve) Handle(ctx context.Context, in resolveAbsent) (struct{}, error) {
	ok, err := h.s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE "+eligible+")", cask.Args{"id": in.ID, "backend": h.s.backend, "checks": in.Checks})
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, ErrStale
	}
	if _, err := h.s.c.Provider.FindByRequest(ctx, in.ID); !errors.Is(err, isle.ErrMissing) {
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, ErrStale
	}
	return h.s.cmd().confirmAbsent.Handle(ctx, confirmAbsent(in))
}
