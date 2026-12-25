package atoll

import (
	"context"
	"time"

	"github.com/luminyra/cask"
)

// Operator is what those who run atoll may do. It checks no token: whoever
// can open the database may use it. operator names them in the audit trail.
type Operator interface {
	// Templates lists every template with its versions.
	Templates(context.Context) ([]Template, error)
	// Publish makes t the current version of its template and offers it to
	// t.Allow and nobody else. It returns the version, a new one unless the
	// current one is the same.
	Publish(ctx context.Context, operator string, t Definition) (int, error)
	// Rollback makes an earlier version the current one.
	Rollback(ctx context.Context, operator, template string, version int) error
	// Disable stops new leases of a template, or allows them again. Those
	// that run go on.
	Disable(ctx context.Context, operator, template string, disabled bool) error
	// Revoke ends every lease of a version, for good, and returns how many.
	Revoke(ctx context.Context, operator, template string, version int) (int, error)
	// SetQuota gives a tenant limits of its own, or, with nil, the
	// configured ones.
	SetQuota(ctx context.Context, operator, tenant string, q *Quota) error
	// Verify tests, with sandboxes of its own, that the backend contains
	// what it runs, and records the result.
	Verify(ctx context.Context, operator string) (Verification, error)
	// Admits returns nil when atoll would admit a lease that fits, and else
	// why not.
	Admits(context.Context) error
	// Leases lists the active leases that f names, all without one, the
	// oldest first.
	Leases(ctx context.Context, f LeaseFilter) ([]ActiveLease, error)
	// StopLeases ends the active leases that f names, which must name some,
	// with what runs in them, and returns how many.
	StopLeases(ctx context.Context, operator string, f LeaseFilter) (int, error)
	// Review lists the leases whose creation has no known outcome.
	Review(context.Context) ([]Unresolved, error)
	ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error
	// Callers returns the IDs of the users and machines of app who have
	// active leases or a quota of their own, without those whose deletion
	// atoll has handled.
	Callers(ctx context.Context, app string) ([]string, error)
	// Holdings says what CallerDeleted would end.
	Holdings(ctx context.Context, app, id string) (Holdings, error)
	// CallerDeleted does for a user or a machine whom Ward deleted what its
	// event would have done.
	CallerDeleted(ctx context.Context, app, id string, at time.Time) error
}

// OpenOperator does not migrate or change controller settings. c needs no
// Identity, and Hosts only to Verify.
func OpenOperator(ctx context.Context, db *cask.DB, c Config) (Operator, error) {
	s, err := newService(db, c)
	if err != nil {
		return nil, err
	}
	stored, err := db.Get[string](ctx, "SELECT backend FROM controller_binding WHERE singleton")
	if err != nil {
		return nil, err
	}
	if stored != s.backend {
		return nil, ErrBackend
	}
	return s, nil
}

// Unresolved is a lease that may or may not have a sandbox.
type Unresolved struct {
	ID       string `json:"id"`
	Tenant   string `json:"tenant"`
	Template string `json:"template"`
	// Checks is how many lookups settled nothing, the last at CheckedAt for
	// the reason Failure: not_visible, access_denied or
	// provider_unavailable.
	Checks    int        `json:"checks"`
	CheckedAt *time.Time `json:"checked_at"`
	Failure   string     `json:"failure"`
	Expires   time.Time  `json:"expires_at"`
}

// Review lists unresolved creation attempts for a trusted operations console.
func (s *Service) Review(ctx context.Context) ([]Unresolved, error) {
	return s.db.List[Unresolved](ctx, "SELECT id,tenant,template,checks,checked_at,failure,expires FROM leases WHERE backend=@backend AND actual='uncertain' AND checks>=@checks ORDER BY checked_at",
		cask.Args{"backend": s.backend, "checks": ReviewThreshold})
}
