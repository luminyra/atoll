package atoll

import (
	"context"

	"github.com/luminyra/crew"
)

// Record accepts only the active generation's terminal result reference.
func (s *Service) Record(ctx context.Context, session crew.Session, ref string) error {
	_, err := s.cmd().record.Handle(ctx, recordResult{Session: session, Ref: ref})
	return err
}

// recordResult is the input of Record.
type recordResult struct {
	Session crew.Session
	Ref     string
}

// Validate refuses what can never be recorded as stale, as a result of a
// session that ended is.
func (in recordResult) Validate() error {
	if in.Session.Generation < 1 || in.Ref == "" || len(in.Ref) > 128 {
		return ErrStale
	}
	return nil
}

type record struct{ s *Service }

func (h record) Handle(ctx context.Context, in recordResult) (struct{}, error) {
	s := h.s
	if s.c.Crew == nil {
		return struct{}{}, ErrStale
	}
	if _, err := s.c.Crew.Heartbeat(ctx, in.Session); err != nil {
		return struct{}{}, ErrStale
	}
	r, err := s.db.Conn(ctx).ExecContext(ctx, `UPDATE leases SET result=$3 WHERE id=$1 AND generation=$2 AND desired='running' AND actual='running' AND expires>now() AND result=''`,
		in.Session.Executor, in.Session.Generation, in.Ref)
	if err != nil {
		return struct{}{}, err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return struct{}{}, ErrStale
	}
	return struct{}{}, nil
}
