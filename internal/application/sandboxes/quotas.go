package sandboxes

import (
	"context"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// SetQuota sets or clears (when q is nil) a tenant's custom quota.
func (s *Service) SetQuota(ctx context.Context, operator, tenant string, q *sandbox.Quota) error {
	_, err := s.cmd().setQuota.Handle(ctx, setQuota{Operator: operator, Tenant: tenant, Quota: q})
	return err
}

type setQuota struct {
	Operator, Tenant string
	Quota            *sandbox.Quota
}

func (in setQuota) Validate() error { return sandbox.ValidateQuota(in.Tenant, in.Quota) }

type quota struct{ s *Service }

func (h quota) Handle(ctx context.Context, in setQuota) (struct{}, error) {
	if err := h.s.c.Store.SetQuota(ctx, in.Tenant, in.Quota); err != nil {
		return struct{}{}, err
	}
	if in.Quota == nil {
		return struct{}{}, h.s.record(ctx, in.Operator, "quota.clear", "tenant", in.Tenant, nil)
	}
	q := *in.Quota
	return struct{}{}, h.s.record(ctx, in.Operator, "quota.set", "tenant", in.Tenant, map[string]any{
		"leases": q.Leases, "cpu": q.CPU, "memory_mib": q.MemoryMiB,
	})
}
