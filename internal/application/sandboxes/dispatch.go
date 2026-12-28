package sandboxes

import (
	"context"
	"log/slog"
	"sync"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

type queue struct {
	ids chan string

	sync.Mutex
	open bool
	done map[string]chan struct{}
}

func (s *Service) enqueue(id string) {
	q := &s.queue
	q.Lock()
	defer q.Unlock()
	if !q.open || q.done[id] != nil {
		return
	}
	select {
	case q.ids <- id:
		q.done[id] = make(chan struct{})
	default:
	}
}

// Dispatched returns a channel that closes once Dispatch finishes handling id,
// or nil if Dispatch is not currently tracking id.
func (s *Service) Dispatched(id string) <-chan struct{} {
	s.queue.Lock()
	defer s.queue.Unlock()
	return s.queue.done[id]
}

// PendingDispatches returns how many leases Dispatch is currently tracking.
func (s *Service) PendingDispatches() int {
	s.queue.Lock()
	defer s.queue.Unlock()
	return len(s.queue.done)
}

func (s *Service) settled(id string) {
	s.queue.Lock()
	defer s.queue.Unlock()
	if c := s.queue.done[id]; c != nil {
		close(c)
		delete(s.queue.done, id)
	}
}

// Dispatch starts admitted leases immediately, up to Config.Parallel at once,
// until ctx ends.
func (s *Service) Dispatch(ctx context.Context) error {
	q := &s.queue
	q.Lock()
	q.open, q.done = true, map[string]chan struct{}{}
	q.Unlock()
	if s.c.OnDispatchState != nil {
		s.c.OnDispatchState(true)
	}
	var wait sync.WaitGroup
	slots := make(chan struct{}, s.c.Parallel)
	defer func() {
		q.Lock()
		q.open = false
		q.Unlock()
		if s.c.OnDispatchState != nil {
			s.c.OnDispatchState(false)
		}
		wait.Wait()
		for {
			select {
			case id := <-q.ids:
				s.settled(id)
			default:
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		select {
		case <-ctx.Done():
			return nil
		case id := <-q.ids:
			wait.Go(func() {
				defer func() { <-slots }()
				ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), sandbox.LeaseTimeout)
				defer stop()
				_, err := s.cmd().reconcile.Handle(ctx, reconcileLease{ID: id, Patient: true})
				s.settled(id)
				if err != nil {
					slog.WarnContext(ctx, "atoll could not start a sandbox at once", slog.String("lease", id), slog.Any("error", err))
				}
			})
		}
	}
}

// Warm maintains warm spare sandboxes for recently used templates.
func (s *Service) Warm(ctx context.Context) error {
	if !s.c.Provider.SupportsWarm() {
		return nil
	}
	if err := s.open(ctx); err != nil {
		return s.c.Provider.Warm(ctx, nil)
	}
	rows, err := s.c.Store.WarmDemand(ctx, s.backend, s.c.WarmFor.Seconds())
	if err != nil {
		return err
	}
	all, err := s.c.Store.TotalUsage(ctx)
	if err != nil {
		return err
	}
	total := sandbox.Usage{Leases: s.c.Limits.TotalLeases, CPU: s.c.Limits.TotalCPU, Memory: s.c.Limits.TotalMemoryMiB}
	var list []sandbox.Spare
	for _, r := range rows {
		v := r.Version
		if err := s.admitsCredentials(ctx, v.Credentials); err != nil {
			continue
		}
		credentials, err := s.credentials(v.Credentials)
		if err != nil {
			continue
		}
		n := 0
		for n < min(v.Warm, r.Used) && all.Over(total, v.CPU, v.MemoryMiB) == "" {
			n++
			all = sandbox.Usage{Leases: all.Leases + 1, CPU: all.CPU + v.CPU, Memory: all.Memory + v.MemoryMiB}
		}
		if n > 0 {
			list = append(list, sandbox.Spare{Spec: s.spec(v, credentials), Count: n})
		}
	}
	return s.c.Provider.Warm(ctx, list)
}

// Cool deletes all warm spare sandboxes when atoll stops.
func (s *Service) Cool(ctx context.Context) error {
	if s.c.Provider.SupportsWarm() {
		return s.c.Provider.Warm(ctx, nil)
	}
	return nil
}
