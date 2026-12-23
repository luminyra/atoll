package atoll

import (
	"context"

	"github.com/luminyra/cask"
)

// bindController is the input of Bind; the controller binds itself.
type bindController struct{}

// bind records the backend of this controller, in a transaction that fails
// with ErrBackend while leases of another backend are active.
type bind struct{ s *Service }

func (h bind) Handle(ctx context.Context, _ bindController) (struct{}, error) {
	// Serialize reconfiguration with admissions. Old controllers cannot
	// reserve new leases after another backend has taken over.
	args := cask.Args{"backend": h.s.backend}
	if _, err := h.s.db.Exec(ctx, "INSERT INTO controller_binding VALUES(true,@backend) ON CONFLICT(singleton) DO UPDATE SET backend=excluded.backend", args); err != nil {
		return struct{}{}, err
	}
	incompatible, err := h.s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE actual<>'gone' AND backend<>@backend)", args)
	if err == nil && incompatible {
		err = ErrBackend
	}
	return struct{}{}, err
}
