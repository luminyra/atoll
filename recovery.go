package atoll

import (
	"context"
	"fmt"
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
