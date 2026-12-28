package sandboxes

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Apply admits a lease of a template for the caller of token, or replays an
// earlier Apply with the same idempotency key.
func (s *Service) Apply(ctx context.Context, token, key string, o sandbox.Order) (sandbox.Lease, error) {
	l, err := s.cmd().apply.Handle(ctx, applyLease{Token: token, Key: key, Order: o})
	if err == nil && l.State == "queued" {
		s.enqueue(l.ID)
	}
	return l, err
}

type applyLease struct {
	Token, Key string
	sandbox.Order
}

func (in applyLease) Bearer() string  { return in.Token }
func (in applyLease) Validate() error { return in.Order.Validate(in.Key) }

type apply struct{ s *Service }

func (h apply) Handle(ctx context.Context, in applyLease) (sandbox.Lease, error) {
	s, c := h.s, callerOf(ctx)
	body, err := json.Marshal(in.Order, json.Deterministic(true))
	if err != nil {
		return sandbox.Lease{}, sandbox.ErrInvalid
	}
	hash := sandbox.Digest(in.Key, string(body))
	why, closed := s.closed(ctx)
	var out sandbox.LeaseRecord
	var reason string
	err = s.c.Store.Tx(ctx, func(ctx context.Context) error {
		backend, err := s.c.Store.LockControllerBinding(ctx)
		if err != nil {
			return err
		}
		if backend != s.backend {
			return sandbox.ErrBackend
		}
		if gone, err := s.c.Store.IsCallerDeleted(ctx, c); err != nil {
			return err
		} else if gone {
			return sandbox.Refuse(sandbox.ErrDenied, "your account was deleted")
		}
		existing, found, err := s.c.Store.FindLeaseByRequest(ctx, c.Tenant(), c.ID, in.Key)
		if err != nil {
			return err
		}
		if found {
			if existing.Backend != s.backend {
				return sandbox.ErrStale
			}
			if existing.InputHash != hash {
				return sandbox.Refuse(sandbox.ErrConflict, "the Idempotency-Key was used for another request")
			}
			out = existing
			return nil
		}
		if closed != nil {
			reason = why
			return closed
		}
		v, err := s.c.Store.GetOfferedVersionForShare(ctx, in.Template, c)
		if errors.Is(err, sandbox.ErrMissing) {
			return sandbox.Refuse(sandbox.ErrDenied, "no such template for you")
		}
		if err != nil {
			return err
		}
		caps, err := s.c.Provider.Capabilities(ctx)
		if err != nil {
			return err
		}
		if err := templateCompatibility(s.c.Provider, caps, v); err != nil {
			return err
		}
		if err := s.admitsCredentials(ctx, v.Credentials); err != nil {
			if errors.Is(err, sandbox.ErrClosed) {
				reason = "unverified"
			}
			return err
		}
		ttl := in.TTLSeconds
		if ttl == 0 {
			ttl = v.DefaultTTL
		}
		if ttl > v.MaxTTL {
			return sandbox.Refuse(sandbox.ErrInvalid, fmt.Sprintf("the template allows at most %s", time.Duration(v.MaxTTL)*time.Second))
		}
		if reason, err = s.fits(ctx, c.Tenant(), v); err != nil {
			return err
		}
		out, err = s.c.Store.InsertLease(ctx, uuid.NewV7().String(), c.Tenant(), c.ID, in.Key, hash, v, in.Env, ttl, v.MaxTTL, s.backend)
		return err
	})
	if reason != "" {
		s.c.Observer.refused(reason)
	}
	if err != nil {
		return sandbox.Lease{}, err
	}
	return out.Public(), nil
}

func (s *Service) fits(ctx context.Context, tenant string, v sandbox.Version) (string, error) {
	all, err := s.c.Store.TotalUsage(ctx)
	if err != nil {
		return "", err
	}
	own, err := s.c.Store.TenantUsage(ctx, tenant)
	if err != nil {
		return "", err
	}
	limit := sandbox.Usage{Leases: s.c.Limits.Leases, CPU: s.c.Limits.CPU, Memory: s.c.Limits.MemoryMiB}
	if set, ok, err := s.c.Store.TenantQuota(ctx, tenant); err != nil {
		return "", err
	} else if ok {
		limit = set
	}
	if what := own.Over(limit, v.CPU, v.MemoryMiB); what != "" {
		return "tenant", sandbox.Refuse(sandbox.ErrQuota, "your sandboxes are at the limit of "+what)
	}
	total := sandbox.Usage{Leases: s.c.Limits.TotalLeases, CPU: s.c.Limits.TotalCPU, Memory: s.c.Limits.TotalMemoryMiB}
	if what := all.Over(total, v.CPU, v.MemoryMiB); what != "" {
		return "capacity", sandbox.Refuse(sandbox.ErrQuota, "the service has no capacity left; try again later")
	}
	return "", nil
}
