package atoll

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Reviewer exposes only the trusted maintenance operations.
type Reviewer interface {
	Review(context.Context) ([]Lease, error)
	ResolveAbsent(context.Context, string, int, string, string) error
}

// OpenReviewer does not migrate or change controller settings.
func OpenReviewer(ctx context.Context, db *cask.DB, p isle.Provider, backendID string) (Reviewer, error) {
	if db == nil || p == nil {
		return nil, isle.ErrInvalid
	}
	s := &Service{db: db, c: Config{Provider: p, BackendID: backendID}}
	if err := s.identify(); err != nil {
		return nil, err
	}
	var stored string
	if err := db.Pool().QueryRowContext(ctx, "SELECT backend FROM controller_binding WHERE singleton").Scan(&stored); err != nil {
		return nil, err
	}
	if stored != s.backend {
		return nil, ErrBackend
	}
	return s, nil
}

func (s *Service) identify() error {
	target := s.c.BackendID
	if p, ok := s.c.Provider.(interface{ BackendID() string }); ok {
		target = p.BackendID() + "|" + target
	} else if strings.TrimSpace(target) == "" {
		return isle.ErrInvalid
	}
	s.backend = fmt.Sprintf("%T:%s", s.c.Provider, target)
	return nil
}

func (s *Service) bind(ctx context.Context) error {
	if err := s.identify(); err != nil {
		return err
	}
	spec := s.c.Template
	body, err := json.Marshal([]any{spec.Template, spec.Image, spec.CPU, spec.MemoryMiB, spec.Require})
	if err != nil {
		return err
	}
	s.revision = fmt.Sprintf("%x", sha256.Sum256(body))
	return s.db.Tx(ctx, func(ctx context.Context) error {
		tx := s.db.TxOf(ctx)
		// Serialize reconfiguration with admissions. Old controllers cannot
		// reserve new leases after another backend has taken over.
		if _, err := tx.ExecContext(ctx, `INSERT INTO controller_binding VALUES(true,$1,$2)
 ON CONFLICT(singleton) DO UPDATE SET backend=excluded.backend, revision=excluded.revision`, s.backend, s.revision); err != nil {
			return err
		}
		var incompatible bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE actual<>'gone' AND backend<>$1)", s.backend).Scan(&incompatible); err != nil {
			return err
		}
		if incompatible {
			return ErrBackend
		}
		return nil
	})
}

const ReviewThreshold = 3

func (s *Service) deferLookup(ctx context.Context, l Lease, cause error) error {
	reason := "provider_unavailable"
	switch {
	case errors.Is(cause, isle.ErrMissing):
		reason = "not_visible"
	case errors.Is(cause, isle.ErrDenied):
		reason = "access_denied"
	}
	res, err := s.db.Pool().ExecContext(ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=$2,
 retry_at=now()+interval '1 second' * (1 << least(checks,8))
 WHERE id=$1 AND actual='uncertain' AND checks=$3`, l.ID, reason, l.Checks)
	if err != nil {
		return errors.Join(cause, err)
	}
	if n, e := res.RowsAffected(); e == nil && n == 1 && l.Checks+1 == ReviewThreshold {
		slog.Warn("atoll lease requires review", "lease", l.ID, "reason", reason)
	}
	return cause
}

// Review lists unresolved creation attempts for a trusted operations console.
func (s *Service) Review(ctx context.Context) ([]Lease, error) {
	rows, err := s.db.Pool().QueryContext(ctx, "SELECT "+columns+" FROM leases WHERE backend=$1 AND actual='uncertain' AND checks>=$2 ORDER BY checked_at", s.backend, ReviewThreshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Lease
	for rows.Next() {
		l, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

// ResolveAbsent requires an authenticated operator and independent evidence
// that no creation is in flight. It is intentionally outside the tenant API.
func (s *Service) ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error {
	if strings.TrimSpace(operator) == "" || strings.TrimSpace(evidence) == "" || len(operator) > 128 || len(evidence) > 256 || checks < ReviewThreshold {
		return isle.ErrInvalid
	}
	var ok bool
	const eligible = `id=$1 AND backend=$2 AND checks=$3 AND actual='uncertain' AND failure='not_visible' AND expires<=now() AND external_id=''`
	if err := s.db.Pool().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE "+eligible+")", id, s.backend, checks).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrStale
	}
	if _, err := s.c.Provider.FindByRequest(ctx, id); !errors.Is(err, isle.ErrMissing) {
		if err != nil {
			return err
		}
		return ErrStale
	}
	return s.db.Tx(ctx, func(ctx context.Context) error {
		tx := s.db.TxOf(ctx)
		res, err := tx.ExecContext(ctx, "UPDATE leases SET actual='gone',desired='gone',retry_at=NULL WHERE "+eligible, id, s.backend, checks)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrStale
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO lease_resolutions(lease_id,operator_id,evidence_ref,checks) VALUES($1,$2,$3,$4)", id, operator, evidence, checks)
		return err
	})
}
