package atoll

import (
	"context"
	"regexp"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Quota bounds the active leases of one tenant.
type Quota struct{ Leases, CPU, MemoryMiB int }

// SetQuota implements Operator.
func (s *Service) SetQuota(ctx context.Context, operator, tenant string, q *Quota) error {
	_, err := s.cmd().setQuota.Handle(ctx, setQuota{Operator: operator, Tenant: tenant, Quota: q})
	return err
}

// setQuota is the input of SetQuota.
type setQuota struct {
	Operator, Tenant string
	Quota            *Quota
}

var tenantName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}/(org|user)/[A-Za-z0-9_-]{1,128}$`)

func (in setQuota) Validate() error {
	if !tenantName.MatchString(in.Tenant) {
		return refuse(isle.ErrInvalid, "a tenant is APP/org/ORGANIZATION or APP/user/USER")
	}
	if q := in.Quota; q != nil && (q.Leases < 0 || q.CPU < 0 || q.MemoryMiB < 0) {
		return refuse(isle.ErrInvalid, "limits must not be negative")
	}
	return nil
}

type quota struct{ s *Service }

func (h quota) Handle(ctx context.Context, in setQuota) (struct{}, error) {
	if in.Quota == nil {
		if _, err := h.s.db.Exec(ctx, "DELETE FROM quotas WHERE tenant=@tenant", cask.Args{"tenant": in.Tenant}); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, h.s.record(ctx, in.Operator, "quota.clear", "tenant", in.Tenant, nil)
	}
	q := *in.Quota
	if _, err := h.s.db.Exec(ctx, `INSERT INTO quotas(tenant,leases,cpu,memory_mib) VALUES(@tenant,@leases,@cpu,@memory)
 ON CONFLICT(tenant) DO UPDATE SET leases=excluded.leases,cpu=excluded.cpu,memory_mib=excluded.memory_mib,updated_at=now()`,
		cask.Args{"tenant": in.Tenant, "leases": q.Leases, "cpu": q.CPU, "memory": q.MemoryMiB}); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.record(ctx, in.Operator, "quota.set", "tenant", in.Tenant, map[string]any{"leases": q.Leases, "cpu": q.CPU, "memory_mib": q.MemoryMiB})
}
