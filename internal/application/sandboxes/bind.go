package sandboxes

import (
	"context"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

type bindController struct{}

type bind struct{ s *Service }

func (h bind) Handle(ctx context.Context, _ bindController) (struct{}, error) {
	incompatible, err := h.s.c.Store.BindController(ctx, h.s.backend)
	if err == nil && incompatible {
		err = sandbox.ErrBackend
	}
	return struct{}{}, err
}
