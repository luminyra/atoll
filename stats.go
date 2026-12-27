package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/isle"
)

// Stats is the workload snapshot returned by the provider.
type Stats = isle.Stats

// StatsProvider is the optional provider capability for workload readings.
type StatsProvider = isle.StatsProvider

// Stats reports one sample for a running lease of the caller.
func (s *Service) Stats(ctx context.Context, token, id string) (Stats, error) {
	return s.cmd().stats.Handle(ctx, readStats{Token: token, ID: id})
}

type readStats struct{ Token, ID string }

func (in readStats) bearer() string { return in.Token }

type stats struct{ s *Service }

func (h stats) Handle(ctx context.Context, in readStats) (Stats, error) {
	// Polling metrics must not update last_used_at or wait out a network hold.
	l, err := h.s.own(ctx, in.ID)
	if err != nil {
		return Stats{}, err
	}
	if !l.usable() || l.ExternalID == "" {
		return Stats{}, ErrStale
	}
	p, ok := h.s.c.Provider.(StatsProvider)
	if !ok {
		return Stats{}, refuse(isle.ErrUnsupported, "container stats unavailable on this backend")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// Isle resolves the request for warm containers from their sidecar.
	x, err := h.s.c.Provider.Get(ctx, l.ExternalID)
	if errors.Is(err, isle.ErrMissing) {
		return Stats{}, ErrStale
	}
	if err != nil {
		return Stats{}, err
	}
	if x.Request != l.ID || x.ID != l.ExternalID || x.State != isle.StateRunning {
		return Stats{}, ErrStale
	}
	out, err := p.Stats(ctx, x.ID)
	if errors.Is(err, isle.ErrMissing) {
		return Stats{}, ErrStale
	}
	if err != nil {
		return Stats{}, err
	}
	// Docker collects two readings. A stop may race the second one.
	current, err := h.s.own(ctx, in.ID)
	if err != nil {
		return Stats{}, err
	}
	if !current.usable() || current.ExternalID != x.ID {
		return Stats{}, ErrStale
	}
	return out, nil
}
