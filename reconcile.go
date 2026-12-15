package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

func (s *Service) Job(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.reconcile", Schedule: tick.Every(interval), Run: s.Sweep}
}

func (s *Service) Sweep(ctx context.Context) error {
	rows, err := s.db.Pool().QueryContext(ctx, "SELECT id FROM leases WHERE actual<>'gone' AND backend=$1 AND (retry_at IS NULL OR retry_at<=now()) ORDER BY expires", s.backend)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := s.step(ctx, id); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) step(ctx context.Context, id string) error {
	pool := s.db.Pool()
	l, err := scan(pool.QueryRowContext(ctx, `UPDATE leases SET desired=CASE WHEN expires<=now() THEN 'gone' ELSE desired END WHERE id=$1 RETURNING `+columns, id))
	if err != nil || l.Actual == "gone" {
		return err
	}
	if l.Backend != s.backend {
		return ErrStale
	}
	p := s.c.Provider
	var x isle.Instance
	switch l.Actual {
	case "queued":
		if l.Revision != s.revision && l.Desired != "gone" {
			// Only the current controller may retire superseded queued work.
			_, err := pool.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='queued' AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=$2 AND revision=$3)", id, s.backend, s.revision)
			return err
		}
		if l.Desired == "gone" {
			_, err := pool.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='queued'", id)
			return err
		}
		// Persist uncertainty before dispatch. Recovery only searches, never creates again.
		res, err := pool.ExecContext(ctx, "UPDATE leases SET actual='uncertain' WHERE id=$1 AND actual='queued' AND desired='running' AND expires>now() AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=$2 AND revision=$3)", id, s.backend, s.revision)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		spec := s.c.Template
		spec.Request = l.ID
		spec.Expires = l.Expires
		created, err := p.Create(ctx, spec)
		if err != nil {
			if errors.Is(err, isle.ErrInvalid) || errors.Is(err, isle.ErrDenied) || errors.Is(err, isle.ErrUnsupported) {
				_, e := pool.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone' WHERE id=$1 AND actual='uncertain'", id)
				return errors.Join(err, e)
			}
			return err
		}
		x = created
	case "uncertain":
		x, err = p.FindByRequest(ctx, l.ID)
		if err != nil {
			return s.deferLookup(ctx, l, err)
		}
		if x.ID == "" || x.Request != l.ID {
			return s.deferLookup(ctx, l, isle.ErrUnknown)
		}
	default:
		if l.Desired == "gone" {
			return s.destroy(ctx, l)
		}
		x, err = p.Get(ctx, l.External)
		if errors.Is(err, isle.ErrMissing) {
			_, err = pool.ExecContext(ctx, "UPDATE leases SET desired='gone' WHERE id=$1", id)
			if err != nil {
				return err
			}
			return s.destroy(ctx, l)
		}
		if err != nil {
			return err
		}
	}
	if x.ID == "" || x.Request != id || l.External != "" && x.ID != l.External {
		return isle.ErrUnknown
	}
	state := "starting"
	if x.State == "running" {
		state = "running"
	}
	if x.State == "failed" || x.State == "terminated" || x.State == "stopped" {
		state = "failed"
	}
	_, err = pool.ExecContext(ctx, `UPDATE leases SET actual=$2,external_id=$3,retry_at=NULL,failure='',desired=CASE WHEN $2='failed' THEN 'gone' ELSE desired END WHERE id=$1 AND actual<>'gone' AND (external_id='' OR external_id=$3)`, id, state, x.ID)
	return err
}

func (s *Service) destroy(ctx context.Context, l Lease) error {
	if l.Generation > 0 {
		if s.c.Crew == nil {
			return ErrStale
		}
		if err := s.c.Crew.Close(ctx, crew.Session{Executor: l.ID, Generation: l.Generation}, "lease ended"); err != nil {
			return err
		}
	}
	p := s.c.Provider
	current, getErr := p.Get(ctx, l.External)
	if getErr != nil && !errors.Is(getErr, isle.ErrMissing) {
		return getErr
	}
	if getErr == nil {
		if current.ID != l.External || current.Request != l.ID {
			return isle.ErrUnknown
		}
		if err := p.Delete(ctx, l.External); err != nil && !errors.Is(err, isle.ErrMissing) {
			return err
		}
	}
	if _, err := p.Get(ctx, l.External); !errors.Is(err, isle.ErrMissing) {
		return isle.ErrUnknown
	}
	_, err := s.db.Pool().ExecContext(ctx, "UPDATE leases SET actual='gone' WHERE id=$1 AND desired='gone'", l.ID)
	return err
}
