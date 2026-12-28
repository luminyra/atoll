// Package persistence implements atoll's PostgreSQL persistence, migrations,
// schema upgrade, and audit trail adapters using cask and wake.
package persistence

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/cask"
)

var _ sandboxes.Store = (*Store)(nil)

// Store implements sandboxes.Store over PostgreSQL via cask.DB.
type Store struct {
	db *cask.DB
}

// NewStore wraps db as a sandboxes.Store.
func NewStore(db *cask.DB) *Store { return &Store{db: db} }

// DB returns the underlying cask.DB.
func (s *Store) DB() *cask.DB { return s.db }

// Tx runs fn inside a database transaction.
func (s *Store) Tx(ctx context.Context, fn func(context.Context) error) error {
	return s.db.Tx(ctx, fn)
}

// SQL row projections with cask.JSON wrappers.
type leaseRow struct {
	ID, Tenant, Actor, InputHash, Template string
	Version                                int
	CPU                                    int `db:"cpu"`
	MemoryMiB                              int `db:"memory_mib"`
	DiskMiB                                int `db:"disk_mib"`
	Env                                    cask.JSON[map[string]string]
	Desired, Actual, EndReason, Backend    string
	ExternalID                             string
	Expires, MaxExpires, CreatedAt         time.Time
	StartedAt, EndedAt                     *time.Time
	Checks, Absent                         int
	CheckedAt                              *time.Time
	Failure                                string
	Generation                             int64
	Result                                 string
}

func (r leaseRow) toDomain() sandbox.LeaseRecord {
	return sandbox.LeaseRecord{
		ID: r.ID, Tenant: r.Tenant, Actor: r.Actor, InputHash: r.InputHash, Template: r.Template,
		Version: r.Version, CPU: r.CPU, MemoryMiB: r.MemoryMiB, DiskMiB: r.DiskMiB,
		Env: r.Env.V, Desired: r.Desired, Actual: r.Actual, EndReason: r.EndReason, Backend: r.Backend,
		ExternalID: r.ExternalID, Expires: r.Expires, MaxExpires: r.MaxExpires, CreatedAt: r.CreatedAt,
		StartedAt: r.StartedAt, EndedAt: r.EndedAt, Checks: r.Checks, Absent: r.Absent,
		CheckedAt: r.CheckedAt, Failure: r.Failure, Generation: r.Generation, Result: r.Result,
	}
}

type versionRow struct {
	Template    string
	Version     int
	Image       string
	CPU         int   `db:"cpu"`
	MemoryMiB   int   `db:"memory_mib"`
	DiskMiB     int   `db:"disk_mib"`
	DefaultTTL  int64 `db:"default_ttl_seconds"`
	MaxTTL      int64 `db:"max_ttl_seconds"`
	Public      bool
	Domains     cask.JSON[[]string]
	Previews    bool
	Credentials cask.JSON[[]sandbox.Credential]
	Warm        int
	CreatedBy   string
	CreatedAt   time.Time
	RevokedAt   *time.Time
}

func (r versionRow) toDomain() sandbox.Version {
	return sandbox.Version{
		Template: r.Template, Version: r.Version, Image: r.Image,
		CPU: r.CPU, MemoryMiB: r.MemoryMiB, DiskMiB: r.DiskMiB,
		DefaultTTL: r.DefaultTTL, MaxTTL: r.MaxTTL, Public: r.Public,
		Domains: r.Domains.V, Previews: r.Previews, Credentials: r.Credentials.V,
		Warm: r.Warm, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, RevokedAt: r.RevokedAt,
	}
}

const (
	leaseColumns   = `id,tenant,actor,input_hash,template,version,cpu,memory_mib,disk_mib,env,desired,actual,end_reason,backend,external_id,expires,max_expires,created_at,started_at,ended_at,checks,absent,checked_at,failure,generation,result`
	versionColumns = `v.template,v.version,v.image,v.cpu,v.memory_mib,v.disk_mib,v.default_ttl_seconds,v.max_ttl_seconds,v.public,v.domains,v.previews,v.credentials,v.warm,v.created_by,v.created_at,v.revoked_at`
	offeredSQL     = `EXISTS(SELECT 1 FROM template_access a WHERE a.template=t.name AND a.app_id=@app AND a.organization_id IN ('',@org))`
	commandColumns = `id,lease_id,input_hash,state,reason,external_id,timeout_seconds,exit_code,cancel_reason,created_at,started_at,finished_at`
	previewColumns = `id,port,created_at,expires_at`
	eligibleSQL    = `id=@id AND backend=@backend AND checks=@checks AND actual='uncertain' AND failure='not_visible' AND expires<=now() AND external_id=''`
)

// Controller binding.

func (s *Store) BindController(ctx context.Context, backend string) (bool, error) {
	args := cask.Args{"backend": backend}
	if _, err := s.db.Exec(ctx, "INSERT INTO controller_binding VALUES(true,@backend) ON CONFLICT(singleton) DO UPDATE SET backend=excluded.backend", args); err != nil {
		return false, err
	}
	return s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE actual<>'gone' AND backend<>@backend)", args)
}

func (s *Store) LockControllerBinding(ctx context.Context) (string, error) {
	return s.db.Get[string](ctx, "SELECT backend FROM controller_binding WHERE singleton FOR UPDATE")
}

func (s *Store) ControllerBinding(ctx context.Context) (string, error) {
	return s.db.Get[string](ctx, "SELECT backend FROM controller_binding WHERE singleton")
}

// Templates & offers.

func (s *Store) ListOffers(ctx context.Context, caller sandbox.Caller) ([]sandbox.Version, error) {
	rows, err := s.db.List[versionRow](ctx, "SELECT "+versionColumns+` FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 WHERE NOT t.disabled AND v.revoked_at IS NULL AND `+offeredSQL+" ORDER BY t.name", cask.Args{"app": caller.App, "org": caller.Org})
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.Version, len(rows))
	for i, r := range rows {
		out[i] = r.toDomain()
	}
	return out, nil
}

func (s *Store) ListTemplates(ctx context.Context) ([]sandbox.Template, error) {
	type row struct {
		Name     string
		Current  *int
		Disabled bool
	}
	rows, err := s.db.List[row](ctx, "SELECT name,current,disabled FROM templates ORDER BY name")
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.Template, len(rows))
	for i, r := range rows {
		t := sandbox.Template{Name: r.Name, Current: r.Current, Disabled: r.Disabled}
		args := cask.Args{"name": r.Name}
		if t.Allow, err = s.db.List[string](ctx, "SELECT app_id||CASE organization_id WHEN '' THEN '' ELSE '/'||organization_id END FROM template_access WHERE template=@name ORDER BY 1", args); err != nil {
			return nil, err
		}
		versions, err := s.db.List[versionRow](ctx, "SELECT "+versionColumns+" FROM template_versions v WHERE v.template=@name ORDER BY v.version DESC", args)
		if err != nil {
			return nil, err
		}
		type count struct{ Version, Leases int }
		counts, err := s.db.List[count](ctx, "SELECT version,count(*) AS leases FROM leases WHERE template=@name AND actual<>'gone' GROUP BY version", args)
		if err != nil {
			return nil, err
		}
		active := map[int]int{}
		for _, c := range counts {
			active[c.Version] = c.Leases
		}
		for _, vr := range versions {
			v := vr.toDomain()
			t.Versions = append(t.Versions, sandbox.TemplateVersion{
				Version: v.Version, Image: v.Image, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB,
				DefaultTTLSeconds: v.DefaultTTL, MaxTTLSeconds: v.MaxTTL, Public: v.Public, Domains: v.Domains,
				Previews: v.Previews, Credentials: append([]sandbox.Credential{}, v.Credentials...), Warm: v.Warm,
				CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, RevokedAt: v.RevokedAt, Leases: active[v.Version],
			})
		}
		out[i] = t
	}
	return out, nil
}

func (s *Store) GetTemplateVersion(ctx context.Context, template string, version int) (sandbox.Version, error) {
	r, err := s.db.Get[versionRow](ctx, "SELECT "+versionColumns+" FROM template_versions v WHERE template=@template AND version=@version",
		cask.Args{"template": template, "version": version})
	if err != nil {
		return sandbox.Version{}, err
	}
	return r.toDomain(), nil
}

func (s *Store) GetOfferedVersionForShare(ctx context.Context, template string, caller sandbox.Caller) (sandbox.Version, error) {
	r, err := s.db.Get[versionRow](ctx, "SELECT "+versionColumns+` FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 WHERE t.name=@template AND NOT t.disabled AND v.revoked_at IS NULL AND `+offeredSQL+" FOR SHARE OF t",
		cask.Args{"template": template, "app": caller.App, "org": caller.Org})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.Version{}, sandbox.ErrMissing
	}
	if err != nil {
		return sandbox.Version{}, err
	}
	return r.toDomain(), nil
}

func (s *Store) IsTemplateOffered(ctx context.Context, template string, caller sandbox.Caller) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT "+offeredSQL+" FROM templates t WHERE t.name=@template",
		cask.Args{"template": template, "app": caller.App, "org": caller.Org})
}

func (s *Store) PublishTemplate(ctx context.Context, operator string, d sandbox.Definition) (int, error) {
	args := cask.Args{"name": d.Name}
	if _, err := s.db.Exec(ctx, "INSERT INTO templates(name) VALUES(@name) ON CONFLICT(name) DO UPDATE SET updated_at=now()", args); err != nil {
		return 0, err
	}
	number := 0
	current, err := s.db.Get[versionRow](ctx, "SELECT "+versionColumns+" FROM template_versions v JOIN templates t ON t.name=v.template AND t.current=v.version WHERE t.name=@name", args)
	switch {
	case err == nil && current.toDomain().Same(d):
		number = current.Version
	case err != nil && !errors.Is(err, cask.ErrNotFound):
		return 0, err
	default:
		number, err = s.db.Get[int](ctx, `INSERT INTO template_versions(template,version,image,cpu,memory_mib,disk_mib,default_ttl_seconds,max_ttl_seconds,public,domains,previews,credentials,warm,created_by)
 VALUES(@name,(SELECT coalesce(max(version),0)+1 FROM template_versions WHERE template=@name),@image,@cpu,@memory,@disk,@default,@max,@public,@domains,@previews,@credentials,@warm,@operator) RETURNING version`,
			cask.Args{
				"name": d.Name, "image": d.Image, "cpu": d.CPU, "memory": d.MemoryMiB, "disk": d.DiskMiB,
				"default": int64(d.DefaultTTL / time.Second), "max": int64(d.MaxTTL / time.Second),
				"public": d.Public, "domains": cask.JSON[[]string]{V: d.NormalizedDomains()},
				"previews": d.Previews, "credentials": cask.JSON[[]sandbox.Credential]{V: append([]sandbox.Credential{}, d.Credentials...)},
				"warm": d.Warm, "operator": operator,
			})
		if err != nil {
			return 0, err
		}
		if _, err := s.db.Exec(ctx, "UPDATE templates SET current=@version WHERE name=@name", cask.Args{"name": d.Name, "version": number}); err != nil {
			return 0, err
		}
	}
	if _, err := s.db.Exec(ctx, "DELETE FROM template_access WHERE template=@name", args); err != nil {
		return 0, err
	}
	for _, a := range d.Allow {
		app, org, _ := strings.Cut(a, "/")
		if _, err := s.db.Exec(ctx, "INSERT INTO template_access VALUES(@name,@app,@org) ON CONFLICT DO NOTHING", cask.Args{"name": d.Name, "app": app, "org": org}); err != nil {
			return 0, err
		}
	}
	return number, nil
}

func (s *Store) RollbackTemplate(ctx context.Context, name string, version int) (bool, error) {
	res, err := s.db.Exec(ctx, `UPDATE templates SET current=@version,updated_at=now() WHERE name=@name
 AND EXISTS(SELECT 1 FROM template_versions WHERE template=@name AND version=@version AND revoked_at IS NULL)`,
		cask.Args{"name": name, "version": version})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

func (s *Store) DisableTemplate(ctx context.Context, name string, disabled bool) (bool, error) {
	res, err := s.db.Exec(ctx, "UPDATE templates SET disabled=@disabled,updated_at=now() WHERE name=@name",
		cask.Args{"name": name, "disabled": disabled})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

func (s *Store) RevokeTemplateVersion(ctx context.Context, name string, version int) (bool, int, error) {
	args := cask.Args{"name": name, "version": version}
	res, err := s.db.Exec(ctx, `UPDATE templates SET current=CASE WHEN current=@version THEN NULL ELSE current END,updated_at=now() WHERE name=@name
 AND EXISTS(SELECT 1 FROM template_versions WHERE template=@name AND version=@version)`, args)
	if err != nil {
		return false, 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, 0, err
	}
	if _, err := s.db.Exec(ctx, "UPDATE template_versions SET revoked_at=coalesce(revoked_at,now()) WHERE template=@name AND version=@version", args); err != nil {
		return false, 0, err
	}
	res, err = s.db.Exec(ctx, "UPDATE leases SET desired='gone',end_reason='revoked' WHERE template=@name AND version=@version AND desired='running' AND actual<>'gone'", args)
	if err != nil {
		return false, 0, err
	}
	ended, err := res.RowsAffected()
	return true, int(ended), err
}

// Quotas & usage.

func (s *Store) SetQuota(ctx context.Context, tenant string, q *sandbox.Quota) error {
	if q == nil {
		_, err := s.db.Exec(ctx, "DELETE FROM quotas WHERE tenant=@tenant", cask.Args{"tenant": tenant})
		return err
	}
	_, err := s.db.Exec(ctx, `INSERT INTO quotas(tenant,leases,cpu,memory_mib) VALUES(@tenant,@leases,@cpu,@memory)
 ON CONFLICT(tenant) DO UPDATE SET leases=excluded.leases,cpu=excluded.cpu,memory_mib=excluded.memory_mib,updated_at=now()`,
		cask.Args{"tenant": tenant, "leases": q.Leases, "cpu": q.CPU, "memory": q.MemoryMiB})
	return err
}

const usageSumSQL = "SELECT count(*) AS leases, coalesce(sum(cpu),0) AS cpu, coalesce(sum(memory_mib),0) AS memory FROM leases WHERE actual<>'gone'"

func (s *Store) TotalUsage(ctx context.Context) (sandbox.Usage, error) {
	return s.db.Get[sandbox.Usage](ctx, usageSumSQL)
}

func (s *Store) TenantUsage(ctx context.Context, tenant string) (sandbox.Usage, error) {
	return s.db.Get[sandbox.Usage](ctx, usageSumSQL+" AND tenant=@tenant", cask.Args{"tenant": tenant})
}

func (s *Store) TenantQuota(ctx context.Context, tenant string) (sandbox.Usage, bool, error) {
	u, err := s.db.Get[sandbox.Usage](ctx, "SELECT leases, cpu, memory_mib AS memory FROM quotas WHERE tenant=@tenant", cask.Args{"tenant": tenant})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.Usage{}, false, nil
	}
	return u, err == nil, err
}

// Leases.

func (s *Store) FindLeaseByRequest(ctx context.Context, tenant, actor, key string) (sandbox.LeaseRecord, bool, error) {
	r, err := s.db.Get[leaseRow](ctx, "SELECT "+leaseColumns+" FROM leases WHERE tenant=@tenant AND actor=@actor AND request=@request",
		cask.Args{"tenant": tenant, "actor": actor, "request": key})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.LeaseRecord{}, false, nil
	}
	if err != nil {
		return sandbox.LeaseRecord{}, false, err
	}
	return r.toDomain(), true, nil
}

func (s *Store) InsertLease(ctx context.Context, id, tenant, actor, key, hash string, v sandbox.Version, env map[string]string, ttl, maxTTL int64, backend string) (sandbox.LeaseRecord, error) {
	r, err := s.db.Get[leaseRow](ctx, `INSERT INTO leases(id,tenant,actor,request,input_hash,template,version,cpu,memory_mib,disk_mib,env,desired,actual,expires,max_expires,backend)
 VALUES(@id,@tenant,@actor,@request,@hash,@template,@version,@cpu,@memory,@disk,@env,'running','queued',now()+@ttl*interval '1 second',now()+@max*interval '1 second',@backend) RETURNING `+leaseColumns,
		cask.Args{
			"id": id, "tenant": tenant, "actor": actor, "request": key, "hash": hash,
			"template": v.Template, "version": v.Version, "cpu": v.CPU, "memory": v.MemoryMiB, "disk": v.DiskMiB,
			"env": cask.JSON[map[string]string]{V: env}, "ttl": ttl, "max": maxTTL, "backend": backend,
		})
	var cause interface{ SQLState() string }
	if errors.As(err, &cause) && cause.SQLState() == "AT010" {
		return sandbox.LeaseRecord{}, sandbox.Refuse(sandbox.ErrConflict, "the Idempotency-Key belongs to an archived lease")
	}
	if err != nil {
		return sandbox.LeaseRecord{}, err
	}
	return r.toDomain(), nil
}

func (s *Store) OwnLease(ctx context.Context, id string, caller sandbox.Caller, backend string) (sandbox.LeaseRecord, error) {
	r, err := s.db.Get[leaseRow](ctx, "SELECT "+leaseColumns+" FROM leases WHERE id=@id AND tenant=@tenant AND actor=@actor AND backend=@backend",
		cask.Args{"id": id, "tenant": caller.Tenant(), "actor": caller.ID, "backend": backend})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.LeaseRecord{}, sandbox.ErrDenied
	}
	if err != nil {
		return sandbox.LeaseRecord{}, err
	}
	return r.toDomain(), nil
}

func (s *Store) TouchLeaseUsed(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE leases SET last_used_at=now() WHERE id=@id AND (last_used_at IS NULL OR last_used_at<now()-interval '1 minute')", cask.Args{"id": id})
	return err
}

func (s *Store) ListCallerLeases(ctx context.Context, caller sandbox.Caller, backend string, activeOnly bool, limit int) ([]sandbox.LeaseRecord, error) {
	query := "SELECT " + leaseColumns + " FROM leases WHERE tenant=@tenant AND actor=@actor AND backend=@backend"
	if activeOnly {
		query += " AND actual <> 'gone'"
	}
	rows, err := s.db.List[leaseRow](ctx, query+" ORDER BY created_at DESC, id LIMIT @limit",
		cask.Args{"tenant": caller.Tenant(), "actor": caller.ID, "backend": backend, "limit": limit})
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.LeaseRecord, len(rows))
	for i, r := range rows {
		out[i] = r.toDomain()
	}
	return out, nil
}

func (s *Store) StopCallerLease(ctx context.Context, id string, caller sandbox.Caller, backend string) (bool, error) {
	res, err := s.db.Exec(ctx, "UPDATE leases SET end_reason=CASE WHEN desired='running' THEN 'stopped' ELSE end_reason END, desired='gone' WHERE id=@id AND tenant=@tenant AND actor=@actor AND backend=@backend",
		cask.Args{"id": id, "tenant": caller.Tenant(), "actor": caller.ID, "backend": backend})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

func (s *Store) ProlongLease(ctx context.Context, id string, to time.Time) (sandbox.LeaseRecord, error) {
	r, err := s.db.Get[leaseRow](ctx, `UPDATE leases SET expires=greatest(expires,@to) WHERE id=@id AND desired='running' AND actual<>'gone' AND expires>now() AND max_expires>=@to RETURNING `+leaseColumns,
		cask.Args{"id": id, "to": to})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.LeaseRecord{}, sandbox.Refuse(sandbox.ErrStale, "the sandbox ended meanwhile")
	}
	if err != nil {
		return sandbox.LeaseRecord{}, err
	}
	return r.toDomain(), nil
}

func filterWhere(backend string, f sandbox.LeaseFilter) (string, cask.Args) {
	sql, args := "backend=@backend AND actual<>'gone'", cask.Args{"backend": backend}
	for _, c := range []struct{ column, value string }{{"id", f.ID}, {"actor", f.Actor}, {"tenant", f.Tenant}} {
		if c.value != "" {
			sql += " AND " + c.column + "=@" + c.column
			args[c.column] = c.value
		}
	}
	return sql, args
}

func (s *Store) ListActiveLeases(ctx context.Context, backend string, f sandbox.LeaseFilter) ([]sandbox.ActiveLease, error) {
	where, args := filterWhere(backend, f)
	rows, err := s.db.List[leaseRow](ctx, "SELECT "+leaseColumns+" FROM leases WHERE "+where+" ORDER BY created_at, id", args)
	if err != nil {
		return nil, err
	}
	type count struct {
		LeaseID string
		N       int
	}
	counts, err := s.db.List[count](ctx, "SELECT lease_id,count(*) AS n FROM commands WHERE state IN ('starting','running') GROUP BY lease_id")
	if err != nil {
		return nil, err
	}
	running := map[string]int{}
	for _, c := range counts {
		running[c.LeaseID] = c.N
	}
	out := make([]sandbox.ActiveLease, len(rows))
	for i, r := range rows {
		l := r.toDomain()
		out[i] = sandbox.ActiveLease{
			ID: l.ID, Tenant: l.Tenant, Actor: l.Actor, Template: l.Template, Version: l.Version, State: l.Public().State,
			Created: l.CreatedAt, Started: l.StartedAt, Expires: l.Expires, Sandbox: l.ExternalID, Commands: running[l.ID],
		}
	}
	return out, nil
}

func (s *Store) StopFilteredLeases(ctx context.Context, backend string, f sandbox.LeaseFilter) ([]sandbox.LeaseRecord, bool, error) {
	where, args := filterWhere(backend, f)
	rows, err := s.db.List[leaseRow](ctx, "UPDATE leases SET desired='gone',end_reason='operator' WHERE "+where+" AND desired='running' RETURNING "+leaseColumns, args)
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		_, err := s.db.Get[string](ctx, "SELECT id FROM leases WHERE "+where+" LIMIT 1", args)
		if errors.Is(err, cask.ErrNotFound) {
			return nil, false, nil
		}
		return nil, true, err
	}
	out := make([]sandbox.LeaseRecord, len(rows))
	for i, r := range rows {
		out[i] = r.toDomain()
	}
	return out, true, nil
}

func (s *Store) ListDueLeases(ctx context.Context, backend string) ([]string, error) {
	return s.db.List[string](ctx, `SELECT id FROM leases WHERE actual<>'gone' AND backend=@backend
 AND (retry_at IS NULL OR retry_at<=now() OR actual<>'uncertain' AND (desired='gone' OR expires<=now())) ORDER BY expires`, cask.Args{"backend": backend})
}

func (s *Store) ExpireLease(ctx context.Context, id string) (sandbox.LeaseRecord, error) {
	r, err := s.db.Get[leaseRow](ctx, `UPDATE leases SET end_reason=CASE WHEN expires<=now() AND desired='running' THEN 'expired' ELSE end_reason END,
 desired=CASE WHEN expires<=now() THEN 'gone' ELSE desired END WHERE id=@id RETURNING `+leaseColumns, cask.Args{"id": id})
	if err != nil {
		return sandbox.LeaseRecord{}, err
	}
	return r.toDomain(), nil
}

func (s *Store) RetireLease(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE leases SET actual='gone',ended_at=now(),env='{}' WHERE id=@id AND actual='queued' AND desired='gone'", cask.Args{"id": id})
	return err
}

func (s *Store) ClaimLease(ctx context.Context, id, backend string) (bool, error) {
	res, err := s.db.Exec(ctx, "UPDATE leases SET actual='uncertain',dispatched_at=now(),env='{}' WHERE id=@id AND actual='queued' AND desired='running' AND expires>now() AND EXISTS(SELECT 1 FROM controller_binding WHERE backend=@backend)",
		cask.Args{"id": id, "backend": backend})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

func (s *Store) AbandonLease(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE leases SET actual='gone',desired='gone',end_reason='refused',ended_at=now() WHERE id=@id AND actual='uncertain'", cask.Args{"id": id})
	return err
}

func (s *Store) ObserveLease(ctx context.Context, id string, inst sandbox.Instance, enforced bool, pollEvery int) error {
	args := cask.Args{"id": id, "external": inst.ID, "poll": pollEvery}
	set := "actual='starting',retry_at=NULL,checks=CASE WHEN actual='uncertain' THEN 0 ELSE checks END,absent=0"
	switch inst.State {
	case sandbox.StateRunning:
		if enforced {
			set = "actual='running',started_at=coalesce(started_at,now()),checks=0,failure='',retry_at=now()+@poll*interval '1 second'"
		}
	case sandbox.StateFailed, sandbox.StateTerminated, sandbox.StateStopped:
		set = "actual='failed',retry_at=NULL,end_reason=CASE WHEN desired='running' THEN 'failed' ELSE end_reason END,desired='gone'"
	}
	_, err := s.db.Exec(ctx, "UPDATE leases SET external_id=@external,"+set+" WHERE id=@id AND actual<>'gone' AND external_id IN ('',@external)", args)
	return err
}

func (s *Store) DistrustLease(ctx context.Context, id, reason string, grace int) (bool, error) {
	return s.db.Get[bool](ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=@reason,retry_at=now()+interval '1 second',
 end_reason=CASE WHEN checks+1>=@grace AND desired='running' THEN @reason ELSE end_reason END,
 desired=CASE WHEN checks+1>=@grace THEN 'gone' ELSE desired END
 WHERE id=@id AND actual<>'gone' RETURNING desired='gone'`, cask.Args{"id": id, "reason": reason, "grace": grace})
}

func (s *Store) DeferLeaseLookup(ctx context.Context, id, reason string, checks, threshold, absentAfter int) (bool, bool, error) {
	absent, err := s.db.Get[bool](ctx, `UPDATE leases SET checks=checks+1,checked_at=now(),failure=@reason,
 absent=CASE WHEN @reason='not_visible' THEN absent+1 ELSE 0 END,
 retry_at=now()+interval '1 second' * (1 << least(checks,8))
 WHERE id=@id AND actual='uncertain' AND checks=@checks
 RETURNING absent>=@threshold AND external_id='' AND expires<now()-@after*interval '1 second'`,
		cask.Args{"id": id, "reason": reason, "checks": checks, "threshold": threshold, "after": absentAfter})
	if errors.Is(err, cask.ErrNotFound) {
		return false, false, nil
	}
	return err == nil, absent, err
}

func (s *Store) MarkLeaseAbsent(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE leases SET actual='gone',end_reason='absent',desired='gone',ended_at=now(),retry_at=NULL WHERE id=@id", cask.Args{"id": id})
	return err
}

func (s *Store) MarkLeaseMissing(ctx context.Context, id string) error {
	_, err := s.db.Exec(ctx, "UPDATE leases SET end_reason=CASE WHEN desired='running' THEN 'missing' ELSE end_reason END,desired='gone' WHERE id=@id", cask.Args{"id": id})
	return err
}

func (s *Store) ReleaseLease(ctx context.Context, id string) error {
	res, err := s.db.Exec(ctx, "UPDATE leases SET actual='gone',ended_at=now(),env='{}' WHERE id=@id AND desired='gone' AND actual<>'gone'", cask.Args{"id": id})
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE commands SET state=CASE state WHEN 'starting' THEN 'unknown' ELSE 'canceled' END,reason='sandbox_ended',finished_at=now()
 WHERE lease_id=@id AND state IN ('starting','running')`, cask.Args{"id": id})
	return err
}

func (s *Store) ListUnresolvedLeases(ctx context.Context, backend string, threshold int) ([]sandbox.Unresolved, error) {
	return s.db.List[sandbox.Unresolved](ctx, "SELECT id,tenant,template,checks,checked_at,failure,expires FROM leases WHERE backend=@backend AND actual='uncertain' AND checks>=@checks ORDER BY checked_at",
		cask.Args{"backend": backend, "checks": threshold})
}

func (s *Store) IsLeaseEligibleAbsent(ctx context.Context, id, backend string, checks int) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE "+eligibleSQL+")",
		cask.Args{"id": id, "backend": backend, "checks": checks})
}

func (s *Store) ConfirmLeaseAbsent(ctx context.Context, id, backend string, checks int, operator, evidence string) (bool, error) {
	args := cask.Args{"id": id, "backend": backend, "checks": checks}
	res, err := s.db.Exec(ctx, "UPDATE leases SET actual='gone',desired='gone',end_reason='absent',ended_at=now(),retry_at=NULL WHERE "+eligibleSQL, args)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	_, err = s.db.Exec(ctx, "INSERT INTO lease_resolutions(lease_id,operator_id,evidence_ref,checks) VALUES(@id,@operator,@evidence,@checks)",
		cask.Args{"id": id, "operator": operator, "evidence": evidence, "checks": checks})
	return err == nil, err
}

func (s *Store) LeaseCounts(ctx context.Context, backend string) (sandbox.Counts, error) {
	return s.db.Get[sandbox.Counts](ctx, `SELECT count(*) FILTER (WHERE desired='running' AND actual='queued') AS queued,
 count(*) FILTER (WHERE actual='uncertain') AS uncertain,
 count(*) FILTER (WHERE desired='running' AND actual='starting') AS starting,
 count(*) FILTER (WHERE desired='running' AND actual='running') AS running,
 count(*) FILTER (WHERE desired='gone' AND actual<>'uncertain') AS stopping FROM leases WHERE backend=@backend AND actual<>'gone'`, cask.Args{"backend": backend})
}

func (s *Store) WarmDemand(ctx context.Context, backend string, warmForSeconds float64) ([]sandboxes.WarmCandidate, error) {
	type wanted struct {
		versionRow
		Used int
	}
	rows, err := s.db.List[wanted](ctx, "SELECT "+versionColumns+`,l.used FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 JOIN LATERAL (SELECT count(*) AS used FROM leases WHERE template=t.name AND backend=@backend AND created_at>now()-@for*interval '1 second') l ON l.used>0
 WHERE v.warm>0 AND NOT t.disabled AND v.revoked_at IS NULL ORDER BY l.used DESC,t.name`, cask.Args{"backend": backend, "for": warmForSeconds})
	if err != nil {
		return nil, err
	}
	out := make([]sandboxes.WarmCandidate, len(rows))
	for i, r := range rows {
		out[i] = sandboxes.WarmCandidate{Version: r.versionRow.toDomain(), Used: r.Used}
	}
	return out, nil
}

// Sessions.

func (s *Store) IsLeaseLiveForSession(ctx context.Context, id, backend string) (bool, error) {
	var live bool
	err := s.db.Conn(ctx).QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM leases WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND backend=$2)", id, backend).Scan(&live)
	return live, err
}

func (s *Store) SetLeaseGeneration(ctx context.Context, id string, generation int64) (bool, error) {
	res, err := s.db.Conn(ctx).ExecContext(ctx, `UPDATE leases SET generation=$2,result='' WHERE id=$1 AND desired='running' AND actual='running' AND expires>now() AND generation<$2`, id, generation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

func (s *Store) RecordLeaseResult(ctx context.Context, id string, generation int64, ref string) (bool, error) {
	res, err := s.db.Conn(ctx).ExecContext(ctx, `UPDATE leases SET result=$3 WHERE id=$1 AND generation=$2 AND desired='running' AND actual='running' AND expires>now() AND result=''`, id, generation, ref)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1, err
}

// Commands.

func (s *Store) ReserveCommand(ctx context.Context, leaseID, key, hash string, timeoutSec int64, limit int) (sandbox.Command, bool, error) {
	args := cask.Args{"lease": leaseID, "request": key}
	running, err := s.db.Get[bool](ctx, "SELECT desired='running' AND actual='running' AND expires>now() FROM leases WHERE id=@lease FOR UPDATE", args)
	if err != nil {
		return sandbox.Command{}, false, err
	}
	old, err := s.db.Get[sandbox.Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE lease_id=@lease AND request=@request", args)
	if err == nil {
		if old.InputHash != hash {
			return sandbox.Command{}, false, sandbox.Refuse(sandbox.ErrConflict, "the Idempotency-Key was used for another command")
		}
		return old, false, nil
	}
	if !errors.Is(err, cask.ErrNotFound) {
		return sandbox.Command{}, false, err
	}
	if !running {
		return sandbox.Command{}, false, sandbox.Refuse(sandbox.ErrStale, "the sandbox ended")
	}
	open, err := s.db.Get[int](ctx, `SELECT count(*) FROM commands WHERE lease_id=@lease AND (state IN ('starting','running')
 OR state='unknown' AND created_at+timeout_seconds*interval '1 second'>now())`, args)
	if err != nil {
		return sandbox.Command{}, false, err
	}
	if open >= limit {
		return sandbox.Command{}, false, sandbox.Refuse(sandbox.ErrQuota, "the sandbox already runs "+strconv.Itoa(open)+" commands")
	}
	c, err := s.db.Get[sandbox.Command](ctx, "INSERT INTO commands(id,lease_id,request,input_hash,state,timeout_seconds) VALUES(@id,@lease,@request,@hash,'starting',@timeout) RETURNING "+commandColumns,
		cask.Args{"id": uuid.NewV7().String(), "lease": leaseID, "request": key, "hash": hash, "timeout": timeoutSec})
	return c, true, err
}

func (s *Store) DispatchCommand(ctx context.Context, id, external string) (sandbox.Command, error) {
	c, err := s.db.Get[sandbox.Command](ctx, "UPDATE commands SET state='running',external_id=@external,started_at=now() WHERE id=@id AND state='starting' RETURNING "+commandColumns,
		cask.Args{"id": id, "external": external})
	if errors.Is(err, cask.ErrNotFound) {
		return s.CommandByID(ctx, id)
	}
	return c, err
}

func (s *Store) SettleCommand(ctx context.Context, id, state, reason string, exit *int, finished *time.Time) (sandbox.Command, error) {
	c, err := s.db.Get[sandbox.Command](ctx, `UPDATE commands SET state=@state,reason=@reason,exit_code=@exit,finished_at=coalesce(@finished,now())
 WHERE id=@id AND state IN ('starting','running') RETURNING `+commandColumns,
		cask.Args{"id": id, "state": state, "reason": reason, "exit": exit, "finished": finished})
	if errors.Is(err, cask.ErrNotFound) {
		return s.CommandByID(ctx, id)
	}
	return c, err
}

func (s *Store) CommandByID(ctx context.Context, id string) (sandbox.Command, error) {
	return s.db.Get[sandbox.Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE id=@id", cask.Args{"id": id})
}

func (s *Store) LeaseCommand(ctx context.Context, leaseID, id string) (sandbox.Command, error) {
	c, err := s.db.Get[sandbox.Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE id=@id AND lease_id=@lease",
		cask.Args{"id": id, "lease": leaseID})
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.Command{}, sandbox.ErrDenied
	}
	return c, err
}

func (s *Store) ListCommands(ctx context.Context, leaseID string, limit int) ([]sandbox.Command, error) {
	return s.db.List[sandbox.Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE lease_id=@lease ORDER BY created_at DESC, id LIMIT @limit",
		cask.Args{"lease": leaseID, "limit": limit})
}

func (s *Store) SetCommandCancelReason(ctx context.Context, id, reason string) error {
	_, err := s.db.Exec(ctx, "UPDATE commands SET cancel_reason=@reason WHERE id=@id AND state='running' AND cancel_reason=''",
		cask.Args{"id": id, "reason": reason})
	return err
}

func (s *Store) MarkInterruptedCommands(ctx context.Context, afterSeconds float64) error {
	_, err := s.db.Exec(ctx, `UPDATE commands SET state='unknown',reason='interrupted',finished_at=now()
 WHERE state='starting' AND created_at<now()-@after*interval '1 second'`, cask.Args{"after": afterSeconds})
	return err
}

func (s *Store) ListRunningCommands(ctx context.Context, backend string) ([]sandboxes.RunningCommand, error) {
	return s.db.List[sandboxes.RunningCommand](ctx, `SELECT c.id AS command, l.external_id AS sandbox FROM commands c JOIN leases l ON l.id=c.lease_id
 WHERE c.state='running' AND l.backend=@backend AND l.desired='running' AND l.actual IN ('starting','running') ORDER BY c.created_at`, cask.Args{"backend": backend})
}

// Previews.

func (s *Store) OpenPreview(ctx context.Context, id, leaseID string, port int, hash string, expires time.Time, maxPreviews int) (sandbox.Preview, error) {
	args := cask.Args{"id": id, "lease": leaseID, "port": port, "hash": hash, "expires": expires}
	if _, err := s.db.Get[string](ctx, "SELECT id FROM leases WHERE id=@lease FOR UPDATE", args); err != nil {
		return sandbox.Preview{}, err
	}
	if _, err := s.db.Exec(ctx, "DELETE FROM previews WHERE lease_id=@lease AND expires_at<=now()", args); err != nil {
		return sandbox.Preview{}, err
	}
	n, err := s.db.Get[int](ctx, "SELECT count(*) FROM previews WHERE lease_id=@lease", args)
	if err != nil {
		return sandbox.Preview{}, err
	}
	if n >= maxPreviews {
		return sandbox.Preview{}, sandbox.Refuse(sandbox.ErrQuota, "the sandbox has too many previews; close one, or wait until one expires")
	}
	return s.db.Get[sandbox.Preview](ctx, "INSERT INTO previews(id,lease_id,port,token_hash,expires_at) VALUES(@id,@lease,@port,@hash,@expires) RETURNING "+previewColumns, args)
}

func (s *Store) ListPreviews(ctx context.Context, leaseID string) ([]sandbox.Preview, error) {
	return s.db.List[sandbox.Preview](ctx, "SELECT "+previewColumns+" FROM previews WHERE lease_id=@lease AND expires_at>now() ORDER BY created_at,id", cask.Args{"lease": leaseID})
}

func (s *Store) ClosePreview(ctx context.Context, id, leaseID string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM previews WHERE id=@id AND lease_id=@lease", cask.Args{"id": id, "lease": leaseID})
	return err
}

func (s *Store) VisitPreview(ctx context.Context, id, hash, backend string) (sandbox.Visited, error) {
	type row struct {
		LeaseID   string
		Port      int
		ExpiresAt time.Time
	}
	args := cask.Args{"id": id, "hash": hash, "backend": backend}
	r, err := s.db.Get[row](ctx, "SELECT lease_id,port,expires_at FROM previews WHERE id=@id AND token_hash=@hash AND expires_at>now()", args)
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.Visited{}, sandbox.ErrUnauthenticated
	}
	if err != nil {
		return sandbox.Visited{}, err
	}
	args["lease"] = r.LeaseID
	l, err := s.db.Get[leaseRow](ctx, "SELECT "+leaseColumns+" FROM leases WHERE id=@lease AND backend=@backend", args)
	if errors.Is(err, cask.ErrNotFound) {
		return sandbox.Visited{}, sandbox.ErrUnauthenticated
	}
	if err != nil {
		return sandbox.Visited{}, err
	}
	return sandbox.Visited{Port: r.Port, Expires: r.ExpiresAt, Lease: l.toDomain()}, nil
}

// Deleted callers & holdings.

func (s *Store) RecordCallerDeletion(ctx context.Context, app, id string, at time.Time) (bool, error) {
	res, err := s.db.Exec(ctx, "INSERT INTO deleted_callers(app_id,id,deleted_at) VALUES(@app,@id,@at) ON CONFLICT DO NOTHING",
		cask.Args{"app": app, "id": id, "at": at})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return err == nil && n > 0, err
}

func (s *Store) DeleteCallerResources(ctx context.Context, app, id string, everybody bool, ownTenant string) ([]string, []sandbox.LeaseRecord, error) {
	args := cask.Args{"app": app, "id": id, "own": ownTenant}
	quotas, actor := "tenant=@own", "actor=@id AND "
	if everybody {
		quotas, actor = "starts_with(tenant,@app||'/')", ""
	}
	cleared, err := s.db.List[string](ctx, "DELETE FROM quotas WHERE "+quotas+" RETURNING tenant", args)
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.List[leaseRow](ctx, `UPDATE leases SET desired='gone',end_reason='revoked'
 WHERE `+actor+`starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone' RETURNING `+leaseColumns, args)
	if err != nil {
		return nil, nil, err
	}
	if everybody {
		if _, err := s.db.Exec(ctx, "DELETE FROM template_access WHERE app_id=@app", args); err != nil {
			return nil, nil, err
		}
	}
	ended := make([]sandbox.LeaseRecord, len(rows))
	for i, r := range rows {
		ended[i] = r.toDomain()
	}
	return cleared, ended, nil
}

func (s *Store) IsCallerDeleted(ctx context.Context, caller sandbox.Caller) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM deleted_callers WHERE app_id=@app AND id IN (@id,''))",
		cask.Args{"app": caller.App, "id": caller.ID})
}

func (s *Store) ListCallers(ctx context.Context, app, ownPrefix string) ([]string, error) {
	return s.db.List[string](ctx, `SELECT id FROM (
 SELECT actor AS id FROM leases WHERE starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone'
 UNION SELECT substr(tenant,length(@own)+1) FROM quotas WHERE starts_with(tenant,@own)) c
 WHERE NOT EXISTS (SELECT 1 FROM deleted_callers d WHERE d.app_id=@app AND d.id=c.id) ORDER BY id`,
		cask.Args{"app": app, "own": ownPrefix})
}

func (s *Store) CallerHoldings(ctx context.Context, app, id, ownTenant string) (sandbox.Holdings, error) {
	return s.db.Get[sandbox.Holdings](ctx, `SELECT
 (SELECT count(*) FROM leases WHERE actor=@id AND starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone') AS leases,
 EXISTS (SELECT 1 FROM quotas WHERE tenant=@own) AS quota`, cask.Args{"app": app, "id": id, "own": ownTenant})
}

// Verifications & disk readings.

func (s *Store) LatestVerification(ctx context.Context, backend, version, deniedHash string) (bool, bool, error) {
	type found struct{ Contained, Disk bool }
	last, err := s.db.Get[found](ctx, `SELECT network AND peers AND resources AS contained,disk FROM verifications WHERE backend=@backend AND backend_version=@version AND denied_hash=@denied
 ORDER BY created_at DESC, id DESC LIMIT 1`, cask.Args{"backend": backend, "version": version, "denied": deniedHash})
	if errors.Is(err, cask.ErrNotFound) {
		return false, false, nil
	}
	return last.Contained, last.Disk, err
}

func (s *Store) LatestCredentialVerification(ctx context.Context, backend, version, deniedHash string) (bool, error) {
	held, err := s.db.Get[bool](ctx, `SELECT credentials FROM verifications WHERE backend=@backend AND backend_version=@version AND denied_hash=@denied
 ORDER BY created_at DESC, id DESC LIMIT 1`, cask.Args{"backend": backend, "version": version, "denied": deniedHash})
	if errors.Is(err, cask.ErrNotFound) {
		return false, nil
	}
	return held, err
}

func (s *Store) RecordVerification(ctx context.Context, v sandbox.Verification, deniedHash, operator string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO verifications(id,backend,backend_version,denied_hash,network,peers,resources,disk,credentials,checks,operator)
 VALUES(@id,@backend,@version,@denied,@network,@peers,@resources,@disk,@credentials,@checks,@operator)`, cask.Args{
		"id": v.ID, "backend": v.Backend, "version": v.BackendVersion, "denied": deniedHash,
		"network": v.Network, "peers": v.Peers, "resources": v.Resources, "disk": v.Disk, "credentials": v.Credentials,
		"checks": cask.JSON[[]sandbox.Check]{V: v.Checks}, "operator": operator,
	})
	return err
}

func (s *Store) FreeDisk(ctx context.Context, backend string, maxAgeSeconds float64) (int64, bool, error) {
	mib, err := s.db.Get[int64](ctx, "SELECT free_mib FROM disk_readings WHERE backend=@backend AND read_at>now()-@age*interval '1 second'",
		cask.Args{"backend": backend, "age": maxAgeSeconds})
	if errors.Is(err, cask.ErrNotFound) {
		return 0, false, nil
	}
	return mib, err == nil, err
}

func (s *Store) HasRecentDiskReading(ctx context.Context, backend string, ageSeconds float64) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM disk_readings WHERE backend=@backend AND read_at>now()-@age*interval '1 second')",
		cask.Args{"backend": backend, "age": ageSeconds})
}

func (s *Store) RecordDiskReading(ctx context.Context, backend string, freeMiB, totalMiB int64) error {
	_, err := s.db.Exec(ctx, `INSERT INTO disk_readings(backend,free_mib,total_mib) VALUES(@backend,@free,@total)
 ON CONFLICT(backend) DO UPDATE SET free_mib=excluded.free_mib,total_mib=excluded.total_mib,read_at=now()`,
		cask.Args{"backend": backend, "free": freeMiB, "total": totalMiB})
	return err
}
