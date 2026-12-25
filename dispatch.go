package atoll

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

// queue has the leases that Apply admitted and Dispatch starts at once. It is
// a shortcut: what is lost of it, Sweep starts.
type queue struct {
	ids chan string

	sync.Mutex
	open bool
	// done are closed once Dispatch is through with a lease.
	done map[string]chan struct{}
}

// enqueue has Dispatch start a lease, if it runs and has room.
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

// dispatched returns a channel that closes once Dispatch is through with a
// lease, or nil if it has none of that ID.
func (s *Service) dispatched(id string) <-chan struct{} {
	s.queue.Lock()
	defer s.queue.Unlock()
	return s.queue.done[id]
}

func (s *Service) settled(id string) {
	s.queue.Lock()
	defer s.queue.Unlock()
	if c := s.queue.done[id]; c != nil {
		close(c)
		delete(s.queue.done, id)
	}
}

// Dispatch starts the leases that this Service admits as they come, up to
// Config.Parallel at a time, until ctx ends; it then finishes those that it
// began. Without it they wait for the next Sweep.
func (s *Service) Dispatch(ctx context.Context) error {
	q := &s.queue
	q.Lock()
	q.open, q.done = true, map[string]chan struct{}{}
	q.Unlock()
	var wait sync.WaitGroup
	slots := make(chan struct{}, s.c.Parallel)
	defer func() {
		q.Lock()
		q.open = false
		q.Unlock()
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
				// A creation that is broken off costs more than its end.
				ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), leaseTimeout)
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

// maxWarm bounds Definition.Warm.
const maxWarm = 100

// WarmJob keeps the sandboxes that templates have in advance. It does nothing
// for a provider that is no isle.Warmer.
func (s *Service) WarmJob() tick.Job {
	return tick.Job{Name: "atoll.warm", Schedule: tick.Every(5 * time.Second), Run: s.Warm}
}

// Warm implements WarmJob.
func (s *Service) Warm(ctx context.Context) error {
	p, ok := s.c.Provider.(isle.Warmer)
	if !ok {
		return nil
	}
	if err := s.open(ctx); err != nil {
		// Nobody gets a sandbox now.
		return p.Warm(ctx, nil)
	}
	type wanted struct {
		version
		Used int
	}
	rows, err := s.db.List[wanted](ctx, "SELECT "+versionColumns+`,l.used FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 JOIN LATERAL (SELECT count(*) AS used FROM leases WHERE template=t.name AND backend=@backend AND created_at>now()-@for*interval '1 second') l ON l.used>0
 WHERE v.warm>0 AND NOT t.disabled AND v.revoked_at IS NULL ORDER BY l.used DESC,t.name`, cask.Args{"backend": s.backend, "for": s.c.WarmFor.Seconds()})
	if err != nil {
		return err
	}
	all, err := s.db.Get[usage](ctx, "SELECT count(*) AS leases, coalesce(sum(cpu),0) AS cpu, coalesce(sum(memory_mib),0) AS memory FROM leases WHERE actual<>'gone'")
	if err != nil {
		return err
	}
	total := usage{s.c.Limits.TotalLeases, s.c.Limits.TotalCPU, s.c.Limits.TotalMemoryMiB}
	var list []isle.Spare
	for _, v := range rows {
		if err := s.admitsCredentials(ctx, v.Credentials.V); err != nil {
			continue
		}
		credentials, err := s.credentials(v.Credentials.V)
		if err != nil {
			continue
		}
		n := 0
		for n < min(v.Warm, v.Used) && all.over(total, v.version) == "" {
			n++
			all = usage{all.Leases + 1, all.CPU + v.CPU, all.Memory + v.MemoryMiB}
		}
		if n > 0 {
			list = append(list, isle.Spare{Spec: s.spec(v.version, credentials), Count: n})
		}
	}
	return p.Warm(ctx, list)
}

// Cool deletes the sandboxes that Warm keeps, when atoll stops.
func (s *Service) Cool(ctx context.Context) error {
	if p, ok := s.c.Provider.(isle.Warmer); ok {
		return p.Warm(ctx, nil)
	}
	return nil
}

// spec is what all sandboxes of a version have in common.
func (s *Service) spec(v version, credentials []isle.Credential) isle.Spec {
	policy := s.egress(v)
	return isle.Spec{
		Template: v.Template, Image: v.Image, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB, Egress: &policy, Credentials: credentials,
	}
}
