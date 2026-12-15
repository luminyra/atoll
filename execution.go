package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
)

func (s *Service) Exec(ctx context.Context, token, id, command string) (string, error) {
	l, err := s.Get(ctx, token, id)
	if err != nil {
		return "", err
	}
	if l.Revision != s.revision || l.Desired != "running" || l.Actual != "running" || !l.Expires.After(time.Now()) {
		return "", ErrStale
	}
	runner, ok := s.c.Provider.(isle.Executor)
	if !ok {
		return "", isle.ErrUnsupported
	}
	ctx, cancel := context.WithDeadline(ctx, l.Expires)
	defer cancel()
	result, err := runner.Exec(ctx, l.External, command)
	if err != nil {
		return "", err
	}
	current, err := s.Get(ctx, token, id)
	if err != nil || current.Desired != "running" || current.Actual != "running" || current.Generation != l.Generation || !current.Expires.After(time.Now()) {
		return "", ErrStale
	}
	return result, nil
}

// Attach is called by a trusted Crew gateway after authenticating the worker.
func (s *Service) Attach(ctx context.Context, id string, open crew.Open) (crew.Opened, error) {
	if s.c.Crew == nil {
		return crew.Opened{}, isle.ErrUnsupported
	}
	var live bool
	if err := s.db.Pool().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND backend=$2 AND revision=$3)", id, s.backend, s.revision).Scan(&live); err != nil || !live {
		return crew.Opened{}, ErrStale
	}
	o, err := s.c.Crew.Open(ctx, id, open)
	if err != nil {
		return o, err
	}
	res, err := s.db.Pool().ExecContext(ctx, `UPDATE leases SET generation=$2,result='' WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND generation<$2`, id, o.Session.Generation)
	if err == nil {
		if n, e := res.RowsAffected(); e == nil && n == 1 {
			return o, nil
		}
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return crew.Opened{}, errors.Join(ErrStale, s.c.Crew.Close(closeCtx, o.Session, "stale"))
}

// Record accepts only the active generation's terminal result reference.
func (s *Service) Record(ctx context.Context, session crew.Session, ref string) error {
	if s.c.Crew == nil || session.Generation < 1 || ref == "" || len(ref) > 128 {
		return ErrStale
	}
	if _, err := s.c.Crew.Heartbeat(ctx, session); err != nil {
		return ErrStale
	}
	r, err := s.db.Pool().ExecContext(ctx, `UPDATE leases SET result=$3 WHERE id=$1 AND generation=$2 AND desired='running' AND actual='running' AND expires>now() AND result=''`, session.Executor, session.Generation, ref)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return ErrStale
	}
	return nil
}
