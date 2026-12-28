package atoll

import (
	"context"
	"time"

	"github.com/luminyra/atoll/internal/adapter/persistence"
	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Operator is what those who run atoll may do. It checks no token: whoever
// can open the database may use it. operator names them in the audit trail.
type Operator interface {
	Templates(context.Context) ([]Template, error)
	Publish(ctx context.Context, operator string, t Definition) (int, error)
	Rollback(ctx context.Context, operator, template string, version int) error
	Disable(ctx context.Context, operator, template string, disabled bool) error
	Revoke(ctx context.Context, operator, template string, version int) (int, error)
	SetQuota(ctx context.Context, operator, tenant string, q *Quota) error
	Verify(ctx context.Context, operator string) (Verification, error)
	Admits(context.Context) error
	Leases(ctx context.Context, f LeaseFilter) ([]ActiveLease, error)
	StopLeases(ctx context.Context, operator string, f LeaseFilter) (int, error)
	Review(context.Context) ([]Unresolved, error)
	ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error
	Callers(ctx context.Context, app string) ([]string, error)
	Holdings(ctx context.Context, app, id string) (Holdings, error)
	CallerDeleted(ctx context.Context, app, id string, at time.Time) error
}

// OpenOperator does not migrate or change controller settings. c needs no
// Identity, and Hosts only to Verify.
func OpenOperator(ctx context.Context, db *cask.DB, c Config) (Operator, error) {
	if db == nil || c.Provider == nil {
		return nil, isle.ErrInvalid
	}
	auditor, err := persistence.NewAuditor(db)
	if err != nil {
		return nil, err
	}
	s := &Service{db: db, c: c, audit: auditor.Recorder()}
	appSvc, err := sandboxes.OpenOperator(ctx, s.appConfigWithAuditor(auditor))
	if err != nil {
		return nil, bridgeError(err)
	}
	s.app = appSvc
	s.appOnce.Do(func() {})
	s.backend = appSvc.Backend()
	s.denied = appSvc.Denied()
	s.deniedHash = appSvc.DeniedHash()
	s.site = appSvc.PreviewSite()
	return s, nil
}
