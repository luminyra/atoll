package sandboxes

import (
	"context"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Record accepts only the active generation's terminal result reference.
func (s *Service) Record(ctx context.Context, session sandbox.Session, ref string) error {
	_, err := s.cmd().record.Handle(ctx, recordResult{Session: session, Ref: ref})
	return err
}

type recordResult struct {
	Session sandbox.Session
	Ref     string
}

func (in recordResult) Validate() error {
	if in.Session.Generation < 1 || in.Ref == "" || len(in.Ref) > 128 {
		return sandbox.ErrStale
	}
	return nil
}

type record struct{ s *Service }

func (h record) Handle(ctx context.Context, in recordResult) (struct{}, error) {
	s := h.s
	if s.c.Sessions == nil {
		return struct{}{}, sandbox.ErrStale
	}
	if err := s.c.Sessions.Heartbeat(ctx, in.Session); err != nil {
		return struct{}{}, sandbox.ErrStale
	}
	ok, err := s.c.Store.RecordLeaseResult(ctx, in.Session.Executor, in.Session.Generation, in.Ref)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.ErrStale
	}
	return struct{}{}, nil
}
