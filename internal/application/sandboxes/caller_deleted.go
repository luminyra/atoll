package sandboxes

import (
	"context"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// CallerDeleted ends every sandbox of a deleted user or machine and records
// the deletion idempotently.
func (s *Service) CallerDeleted(ctx context.Context, app, id string, at time.Time) error {
	_, err := s.cmd().deleteCaller.Handle(ctx, deleteCaller{App: app, ID: id, At: at})
	return err
}

// AppDeleted ends every sandbox of a deleted app, removes its custom quotas
// and template access, and records the deletion idempotently.
func (s *Service) AppDeleted(ctx context.Context, app string, at time.Time) error {
	_, err := s.cmd().deleteCaller.Handle(ctx, deleteCaller{App: app, Everybody: true, At: at})
	return err
}

type deleteCaller struct {
	App, ID   string
	Everybody bool
	At        time.Time
}

func (in deleteCaller) Validate() error {
	if in.App == "" || in.Everybody != (in.ID == "") {
		return sandbox.Refuse(sandbox.ErrInvalid, "an app and an ID are required")
	}
	return nil
}

type callerDeletion struct{ s *Service }

func (h callerDeletion) Handle(ctx context.Context, in deleteCaller) (struct{}, error) {
	if _, err := h.s.c.Store.LockControllerBinding(ctx); err != nil {
		return struct{}{}, err
	}
	inserted, err := h.s.c.Store.RecordCallerDeletion(ctx, in.App, in.ID, in.At)
	if err != nil || !inserted {
		return struct{}{}, err
	}
	reason := "caller_deleted"
	if in.Everybody {
		reason = "app_deleted"
	}
	ownTenant := sandbox.Caller{App: in.App, ID: in.ID}.Tenant()
	cleared, ended, err := h.s.c.Store.DeleteCallerResources(ctx, in.App, in.ID, in.Everybody, ownTenant)
	if err != nil {
		return struct{}{}, err
	}
	for _, tenant := range cleared {
		if err := h.s.record(ctx, "", "quota.clear", "tenant", tenant, map[string]any{"reason": reason}); err != nil {
			return struct{}{}, err
		}
	}
	for _, l := range ended {
		if err := h.s.record(ctx, "", "lease.stop", "lease", l.ID, map[string]any{
			"tenant": l.Tenant, "actor": l.Actor, "template": l.Template, "version": l.Version, "reason": reason,
		}); err != nil {
			return struct{}{}, err
		}
	}
	if in.Everybody {
		return struct{}{}, h.s.record(ctx, "", "app.delete", "app", in.App, map[string]any{"leases": len(ended)})
	}
	return struct{}{}, h.s.record(ctx, "", "caller.delete", "caller", in.ID, map[string]any{"app": in.App, "leases": len(ended)})
}
