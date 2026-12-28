package sandboxes

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Attach opens a session for a running lease through the Sessions port.
func (s *Service) Attach(ctx context.Context, id string, req any) (sandbox.OpenedSession, error) {
	return s.cmd().attach.Handle(ctx, attachSession{ID: id, Req: req})
}

type attachSession struct {
	ID  string
	Req any
}

type attach struct{ s *Service }

func (h attach) Handle(ctx context.Context, in attachSession) (sandbox.OpenedSession, error) {
	s := h.s
	if s.c.Sessions == nil {
		return sandbox.OpenedSession{}, sandbox.ErrUnsupported
	}
	live, err := s.c.Store.IsLeaseLiveForSession(ctx, in.ID, s.backend)
	if err != nil {
		return sandbox.OpenedSession{}, err
	}
	if !live {
		return sandbox.OpenedSession{}, sandbox.ErrStale
	}
	o, err := s.c.Sessions.Open(ctx, in.ID, in.Req)
	if err != nil {
		return o, err
	}
	cause := sandbox.ErrStale
	updated, err := s.c.Store.SetLeaseGeneration(ctx, in.ID, o.Session.Generation)
	if err == nil && updated {
		return o, nil
	}
	if err != nil {
		cause = err
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return sandbox.OpenedSession{}, errors.Join(cause, s.c.Sessions.Close(closeCtx, o.Session, "stale"))
}
