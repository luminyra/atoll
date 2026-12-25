package atoll

import (
	"context"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// CallerDeleted ends every sandbox of a user or a machine whom Ward deleted
// from an app, in whichever organization, with the reason revoked, and admits
// no other for them, whatever token they still hold. The reconciler deletes
// the sandboxes, and their places in the quotas are free once the provider
// confirmed that each is gone. A deletion that is told again changes nothing.
func (s *Service) CallerDeleted(ctx context.Context, app, id string, at time.Time) error {
	_, err := s.cmd().deleteCaller.Handle(ctx, deleteCaller{App: app, ID: id, At: at})
	return err
}

// deleteCaller is the input of CallerDeleted.
type deleteCaller struct {
	App, ID string
	At      time.Time
}

func (in deleteCaller) Validate() error {
	if in.App == "" || in.ID == "" {
		return refuse(isle.ErrInvalid, "an app and an ID are required")
	}
	return nil
}

// callerDeletion runs in a transaction that locks the controller binding, as
// apply does: a lease is admitted before it, and ended here, or refused.
type callerDeletion struct{ s *Service }

func (h callerDeletion) Handle(ctx context.Context, in deleteCaller) (struct{}, error) {
	db := h.s.db
	if _, err := db.Get[string](ctx, "SELECT backend FROM controller_binding WHERE singleton FOR UPDATE"); err != nil {
		return struct{}{}, err
	}
	args := cask.Args{"app": in.App, "id": in.ID, "at": in.At, "own": Caller{App: in.App, ID: in.ID}.tenant()}
	res, err := db.Exec(ctx, "INSERT INTO deleted_callers(app_id,id,deleted_at) VALUES(@app,@id,@at) ON CONFLICT DO NOTHING", args)
	if err != nil {
		return struct{}{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return struct{}{}, err
	}
	own, err := db.List[string](ctx, "DELETE FROM quotas WHERE tenant=@own RETURNING tenant", args)
	if err != nil {
		return struct{}{}, err
	}
	for _, tenant := range own {
		if err := h.s.record(ctx, "", "quota.clear", "tenant", tenant, map[string]any{"reason": "caller_deleted"}); err != nil {
			return struct{}{}, err
		}
	}
	ended, err := db.List[lease](ctx, `UPDATE leases SET desired='gone',end_reason='revoked'
 WHERE actor=@id AND starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone' RETURNING `+columns, args)
	if err != nil {
		return struct{}{}, err
	}
	for _, l := range ended {
		if err := h.s.record(ctx, "", "lease.stop", "lease", l.ID, map[string]any{"tenant": l.Tenant, "actor": l.Actor, "template": l.Template, "version": l.Version, "reason": "caller_deleted"}); err != nil {
			return struct{}{}, err
		}
	}
	return struct{}{}, h.s.record(ctx, "", "caller.delete", "caller", in.ID, map[string]any{"app": in.App, "leases": len(ended)})
}

// deleted reports whether Ward deleted the caller. Under the lock of the
// controller binding, the answer holds until the transaction ends.
func (s *Service) deleted(ctx context.Context, c Caller) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM deleted_callers WHERE app_id=@app AND id=@id)", cask.Args{"app": c.App, "id": c.ID})
}

// Holdings are what a caller has: active leases, and whether an operator gave
// them a quota of their own.
type Holdings struct {
	Leases int
	Quota  bool
}

// Callers implements Operator.
func (s *Service) Callers(ctx context.Context, app string) ([]string, error) {
	return s.db.List[string](ctx, `SELECT id FROM (
 SELECT actor AS id FROM leases WHERE starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone'
 UNION SELECT substr(tenant,length(@own)+1) FROM quotas WHERE starts_with(tenant,@own)) c
 WHERE NOT EXISTS (SELECT 1 FROM deleted_callers d WHERE d.app_id=@app AND d.id=c.id) ORDER BY id`,
		cask.Args{"app": app, "own": Caller{App: app}.tenant()})
}

// Holdings implements Operator.
func (s *Service) Holdings(ctx context.Context, app, id string) (Holdings, error) {
	return s.db.Get[Holdings](ctx, `SELECT
 (SELECT count(*) FROM leases WHERE actor=@id AND starts_with(tenant,@app||'/') AND desired='running' AND actual<>'gone') AS leases,
 EXISTS (SELECT 1 FROM quotas WHERE tenant=@own) AS quota`, cask.Args{"app": app, "id": id, "own": Caller{App: app, ID: id}.tenant()})
}
