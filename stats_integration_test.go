//go:build integration

package atoll

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

type measured struct {
	*fake
	sample func(context.Context, string) (Stats, error)
}

func (m measured) Stats(ctx context.Context, id string) (Stats, error) { return m.sample(ctx, id) }

func TestContainerStats(t *testing.T) {
	p := newFake()
	var s *Service
	var l Lease
	calls := 0
	meter := measured{p, func(ctx context.Context, id string) (Stats, error) {
		calls++
		if id != "s1" {
			t.Fatalf("unexpected instance %s", id)
		}
		if calls == 2 {
			if err := s.Stop(ctx, "alice", l.ID); err != nil {
				t.Fatal(err)
			}
		}
		return Stats{At: time.Now(), Memory: 123}, nil
	}}
	s = ready(t, meter, Config{})
	l = begin(t, s, "alice", "observed")
	if _, err := s.Stats(t.Context(), "bob", l.ID); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	got, err := s.Stats(t.Context(), "alice", l.ID)
	if err != nil || got.Memory != 123 || calls != 1 {
		t.Fatal(got, err, calls)
	}
	p.sandboxes["s1"].Request = "another"
	if _, err := s.Stats(t.Context(), "alice", l.ID); !errors.Is(err, ErrStale) || calls != 1 {
		t.Fatal(err, calls)
	}
	p.sandboxes["s1"].Request = l.ID
	if _, err := s.Stats(t.Context(), "alice", l.ID); !errors.Is(err, ErrStale) || calls != 2 {
		t.Fatal(err, calls)
	}
	if _, err := s.Stats(t.Context(), "alice", l.ID); !errors.Is(err, ErrStale) || calls != 2 {
		t.Fatal(err, calls)
	}
}

func TestContainerStatsUnsupported(t *testing.T) {
	s := ready(t, newFake(), Config{})
	l := begin(t, s, "alice", "unmeasured")
	if _, err := s.Stats(t.Context(), "alice", l.ID); !errors.Is(err, isle.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestContainerStatsDisappearsDuringSample(t *testing.T) {
	p := measured{newFake(), func(context.Context, string) (Stats, error) {
		return Stats{}, isle.ErrMissing
	}}
	s := ready(t, p, Config{})
	l := begin(t, s, "alice", "vanishing")
	if _, err := s.Stats(t.Context(), "alice", l.ID); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}
