//go:build integration

package atoll

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

// A lease starts as it is admitted, without a sweep, and Await answers as
// soon as it runs.
func TestDispatch(t *testing.T) {
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Leases: 50, CPU: 50, TotalLeases: 50, TotalCPU: 50}})
	l, err := s.Apply(t.Context(), "alice", "before", Order{Template: "build"})
	if err != nil || s.dispatched(l.ID) != nil {
		t.Fatal(l, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan error)
	go func() { over <- s.Dispatch(ctx) }()
	for s.queue.Lock(); !s.queue.open; s.queue.Lock() {
		s.queue.Unlock()
		time.Sleep(time.Millisecond)
	}
	s.queue.Unlock()

	// It is not fit at once, like a real one.
	p.change(func() { p.agentErr = isle.ErrUnknown })
	time.AfterFunc(150*time.Millisecond, func() { p.change(func() { p.agentErr = nil }) })
	var wait sync.WaitGroup
	for i := range 20 {
		wait.Go(func() {
			l, err := s.Apply(t.Context(), "alice", fmt.Sprint(i), Order{Template: "build"})
			if err != nil {
				t.Error(err)
				return
			}
			if l, err = s.Await(t.Context(), "alice", l.ID, 10*time.Second); err != nil || l.State != "running" {
				t.Errorf("%+v, %v", l, err)
			}
		})
	}
	wait.Wait()
	if p.created != 20 {
		t.Errorf("%d created", p.created)
	}
	// Somebody else's is not theirs to wait for.
	if _, err := s.Await(t.Context(), "bob", l.ID, time.Second); !errors.Is(err, ErrDenied) {
		t.Error(err)
	}
	// The one from before Dispatch ran is the sweep's, and a replay's too.
	if l, err = s.Apply(t.Context(), "alice", "before", Order{Template: "build"}); err != nil {
		t.Fatal(err)
	}
	if l, err = s.Await(t.Context(), "alice", l.ID, 10*time.Second); err != nil || l.State != "running" {
		t.Errorf("a replay: %+v, %v", l, err)
	}
	stop()
	if err := <-over; err != nil {
		t.Error(err)
	}
	if l, err = s.Apply(t.Context(), "alice", "after", Order{Template: "build"}); err != nil || s.dispatched(l.ID) != nil || s.pendingDispatches() != 0 {
		t.Errorf("after it stopped: %+v, %v", l, err)
	}
	sweep(t, s)
	state(t, s, "alice", l.ID, "running")
}

// Sandboxes are kept in advance for what is in use, as many as were asked
// for, and where there is room.
func TestWarm(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Limits: Limits{Leases: 10, CPU: 50, TotalLeases: 5, TotalCPU: 50}})
	want := func(when string, n int) {
		t.Helper()
		if err := s.Warm(ctx); err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, x := range p.spares {
			got += x.Count
		}
		if got != n {
			t.Errorf("%s: %d in advance, want %d", when, got, n)
		}
	}
	first := begin(t, s, "alice", "one")
	want("a template without warm", 0)
	with := build
	with.Warm = 2
	if n, err := s.Publish(ctx, "op", with); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	want("one was asked for", 1)
	if got := p.spares[0].Spec; got.Image != with.Image || got.MemoryMiB != with.MemoryMiB || got.Egress == nil || got.Request != "" {
		t.Errorf("%+v", got)
	}
	begin(t, s, "alice", "two")
	begin(t, s, "alice", "three")
	want("three were", 2)
	begin(t, s, "alice", "four")
	want("room for one", 1)
	begin(t, s, "alice", "five")
	want("no room", 0)
	if err := s.Stop(ctx, "alice", first.ID); err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	want("room again", 1)
	if err := s.Disable(ctx, "op", "build", true); err != nil {
		t.Fatal(err)
	}
	want("disabled", 0)
	if err := s.Disable(ctx, "op", "build", false); err != nil {
		t.Fatal(err)
	}
	attest(t, s, "1", false, true)
	want("not contained", 0)
	attest(t, s, "1", true, true)
	want("contained again", 1)
	execute(t, s, "UPDATE leases SET created_at=now()-interval '31 minutes'")
	want("nobody asked lately", 0)
	execute(t, s, "UPDATE leases SET created_at=now()")
	want("somebody did", 1)
	if err := s.Cool(ctx); err != nil || len(p.spares) != 0 {
		t.Error("kept after the end")
	}
	with.Warm = maxWarm + 1
	if _, err := s.Publish(ctx, "op", with); !errors.Is(err, isle.ErrInvalid) {
		t.Error(err)
	}
}
