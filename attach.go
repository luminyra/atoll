package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
)

// Attach is called by a trusted Crew gateway after authenticating the worker.
func (s *Service) Attach(ctx context.Context, id string, open crew.Open) (crew.Opened, error) {
	return s.cmd().attach.Handle(ctx, attachSession{ID: id, Open: open})
}

// attachSession is the input of Attach: the lease, which is the Crew
// executor, and the worker's request.
type attachSession struct {
	ID   string
	Open crew.Open
}

// attach opens the session in Crew before it records its generation, so
// that the lease never names a generation Crew does not know. A lease that
// stopped meanwhile closes the session again.
type attach struct{ s *Service }

func (h attach) Handle(ctx context.Context, in attachSession) (crew.Opened, error) {
	s := h.s
	if s.c.Crew == nil {
		return crew.Opened{}, isle.ErrUnsupported
	}
	db := s.db.Conn(ctx)
	var live bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND backend=$2 AND revision=$3)", in.ID, s.backend, s.revision).Scan(&live); err != nil || !live {
		return crew.Opened{}, ErrStale
	}
	o, err := s.c.Crew.Open(ctx, in.ID, in.Open)
	if err != nil {
		return o, err
	}
	res, err := db.ExecContext(ctx, `UPDATE leases SET generation=$2,result='' WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND generation<$2`, in.ID, o.Session.Generation)
	if err == nil {
		if n, e := res.RowsAffected(); e == nil && n == 1 {
			return o, nil
		}
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return crew.Opened{}, errors.Join(ErrStale, s.c.Crew.Close(closeCtx, o.Session, "stale"))
}
