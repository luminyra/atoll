// Package sandboxes implements atoll's CQS application layer: writ.Command
// write handlers and transitions, pure Queries read methods, and outbound
// port interfaces.
package sandboxes

import (
	"context"
	"io"
	"net/url"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// WarmCandidate is a template version with recent lease demand.
type WarmCandidate struct {
	Version sandbox.Version
	Used    int
}

// RunningCommand pairs a running command ID with its sandbox's backend ID.
type RunningCommand struct {
	Command string
	Sandbox string
}

// Route is where HTTP requests for a sandbox port are forwarded.
type Route struct {
	URL    *url.URL
	Header map[string][]string
}

// Identity verifies caller tokens and checks builder authorization.
type Identity interface {
	Verify(ctx context.Context, token string) (sandbox.Caller, error)
	Builder(ctx context.Context, token string) (sandbox.Caller, error)
}

// Auditor records operator and controller changes into the audit trail inside
// the transaction carried by ctx.
type Auditor interface {
	Record(ctx context.Context, operator, action, kind, id string, attrs map[string]any) error
}

// Sessions manages executor sessions (e.g. Crew).
type Sessions interface {
	Open(ctx context.Context, executor string, req any) (sandbox.OpenedSession, error)
	Close(ctx context.Context, session sandbox.Session, reason string) error
	Heartbeat(ctx context.Context, session sandbox.Session) error
}

// Provider is the outbound port to a sandbox backend.
type Provider interface {
	Capabilities(ctx context.Context) (sandbox.Capabilities, error)
	Create(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error)
	Get(ctx context.Context, id string) (sandbox.Instance, error)
	FindByRequest(ctx context.Context, request string) (sandbox.Instance, error)
	Delete(ctx context.Context, id string) error

	Start(ctx context.Context, id string, cmd sandbox.CommandSpec) (string, error)
	Status(ctx context.Context, id, command string) (sandbox.CommandStatus, error)
	Output(ctx context.Context, id, command string, offset int64, limit int) ([]byte, error)
	Cancel(ctx context.Context, id, command string) error

	Upload(ctx context.Context, id, path string, r io.Reader) error
	Download(ctx context.Context, id, path string) (io.ReadCloser, error)
	List(ctx context.Context, id, dir string) ([]sandbox.File, error)
	Remove(ctx context.Context, id, path string) error

	Exec(ctx context.Context, id, line string) (string, error)
	Extend(ctx context.Context, id string, expires time.Time) error
	CheckEgress(ctx context.Context, id string, e sandbox.Egress) error
	Version(ctx context.Context) (string, error)

	// Optional capabilities exposed uniformly through the port.
	BackendID() (string, bool)
	SupportsPorts() bool
	Port(ctx context.Context, id string, port int) (Route, error)
	SupportsStats() bool
	Stats(ctx context.Context, id string) (sandbox.Stats, error)
	SupportsWarm() bool
	Warm(ctx context.Context, list []sandbox.Spare) error
	SupportsReap() bool
	Reap(ctx context.Context) error
}

// Observer receives metric callbacks. Its functions may be nil.
type Observer struct {
	Started func(time.Duration)
	Refused func(reason string)
}

func (o Observer) refused(reason string) {
	if o.Refused != nil {
		o.Refused(reason)
	}
}

// VersionCache stores the cached backend software version.
type VersionCache interface {
	Get(maxAge time.Duration) (string, bool)
	Set(v string)
	Reset()
}

// Store is the outbound persistence port. Methods participate in the
// transaction carried by ctx, if any.
type Store interface {
	Tx(ctx context.Context, fn func(context.Context) error) error

	// Controller binding.
	BindController(ctx context.Context, backend string) (incompatible bool, err error)
	LockControllerBinding(ctx context.Context) (string, error)
	ControllerBinding(ctx context.Context) (string, error)

	// Templates & offers.
	ListOffers(ctx context.Context, caller sandbox.Caller) ([]sandbox.Version, error)
	ListTemplates(ctx context.Context) ([]sandbox.Template, error)
	GetTemplateVersion(ctx context.Context, template string, version int) (sandbox.Version, error)
	GetOfferedVersionForShare(ctx context.Context, template string, caller sandbox.Caller) (sandbox.Version, error)
	IsTemplateOffered(ctx context.Context, template string, caller sandbox.Caller) (bool, error)
	PublishTemplate(ctx context.Context, operator string, d sandbox.Definition) (int, error)
	RollbackTemplate(ctx context.Context, name string, version int) (bool, error)
	DisableTemplate(ctx context.Context, name string, disabled bool) (bool, error)
	RevokeTemplateVersion(ctx context.Context, name string, version int) (found bool, ended int, err error)

	// Quotas & usage.
	SetQuota(ctx context.Context, tenant string, q *sandbox.Quota) error
	TotalUsage(ctx context.Context) (sandbox.Usage, error)
	TenantUsage(ctx context.Context, tenant string) (sandbox.Usage, error)
	TenantQuota(ctx context.Context, tenant string) (sandbox.Usage, bool, error)

	// Leases.
	FindLeaseByRequest(ctx context.Context, tenant, actor, key string) (sandbox.LeaseRecord, bool, error)
	InsertLease(ctx context.Context, id, tenant, actor, key, hash string, v sandbox.Version, env map[string]string, ttl, maxTTL int64, backend string) (sandbox.LeaseRecord, error)
	OwnLease(ctx context.Context, id string, caller sandbox.Caller, backend string) (sandbox.LeaseRecord, error)
	TouchLeaseUsed(ctx context.Context, id string) error
	ListCallerLeases(ctx context.Context, caller sandbox.Caller, backend string, activeOnly bool, limit int) ([]sandbox.LeaseRecord, error)
	StopCallerLease(ctx context.Context, id string, caller sandbox.Caller, backend string) (bool, error)
	ProlongLease(ctx context.Context, id string, to time.Time) (sandbox.LeaseRecord, error)
	ListActiveLeases(ctx context.Context, backend string, f sandbox.LeaseFilter) ([]sandbox.ActiveLease, error)
	StopFilteredLeases(ctx context.Context, backend string, f sandbox.LeaseFilter) (ended []sandbox.LeaseRecord, anyMatching bool, err error)
	ListDueLeases(ctx context.Context, backend string) ([]string, error)
	ExpireLease(ctx context.Context, id string) (sandbox.LeaseRecord, error)
	RetireLease(ctx context.Context, id string) error
	ClaimLease(ctx context.Context, id, backend string) (bool, error)
	AbandonLease(ctx context.Context, id string) error
	ObserveLease(ctx context.Context, id string, inst sandbox.Instance, enforced bool, pollEvery int) error
	DistrustLease(ctx context.Context, id, reason string, grace int) (ended bool, err error)
	DeferLeaseLookup(ctx context.Context, id, reason string, checks, threshold, absentAfter int) (updated bool, absent bool, err error)
	MarkLeaseAbsent(ctx context.Context, id string) error
	MarkLeaseMissing(ctx context.Context, id string) error
	ReleaseLease(ctx context.Context, id string) error
	ListUnresolvedLeases(ctx context.Context, backend string, threshold int) ([]sandbox.Unresolved, error)
	IsLeaseEligibleAbsent(ctx context.Context, id, backend string, checks int) (bool, error)
	ConfirmLeaseAbsent(ctx context.Context, id, backend string, checks int, operator, evidence string) (bool, error)
	LeaseCounts(ctx context.Context, backend string) (sandbox.Counts, error)
	WarmDemand(ctx context.Context, backend string, warmForSeconds float64) ([]WarmCandidate, error)

	// Sessions.
	IsLeaseLiveForSession(ctx context.Context, id, backend string) (bool, error)
	SetLeaseGeneration(ctx context.Context, id string, generation int64) (bool, error)
	RecordLeaseResult(ctx context.Context, id string, generation int64, ref string) (bool, error)

	// Commands.
	ReserveCommand(ctx context.Context, leaseID, key, hash string, timeoutSec int64, limit int) (sandbox.Command, bool, error)
	DispatchCommand(ctx context.Context, id, external string) (sandbox.Command, error)
	SettleCommand(ctx context.Context, id, state, reason string, exit *int, finished *time.Time) (sandbox.Command, error)
	CommandByID(ctx context.Context, id string) (sandbox.Command, error)
	LeaseCommand(ctx context.Context, leaseID, id string) (sandbox.Command, error)
	ListCommands(ctx context.Context, leaseID string, limit int) ([]sandbox.Command, error)
	SetCommandCancelReason(ctx context.Context, id, reason string) error
	MarkInterruptedCommands(ctx context.Context, afterSeconds float64) error
	ListRunningCommands(ctx context.Context, backend string) ([]RunningCommand, error)

	// Previews.
	OpenPreview(ctx context.Context, id, leaseID string, port int, hash string, expires time.Time, maxPreviews int) (sandbox.Preview, error)
	ListPreviews(ctx context.Context, leaseID string) ([]sandbox.Preview, error)
	ClosePreview(ctx context.Context, id, leaseID string) error
	VisitPreview(ctx context.Context, id, hash, backend string) (sandbox.Visited, error)

	// Deleted callers & holdings.
	RecordCallerDeletion(ctx context.Context, app, id string, at time.Time) (inserted bool, err error)
	DeleteCallerResources(ctx context.Context, app, id string, everybody bool, ownTenant string) (clearedQuotas []string, endedLeases []sandbox.LeaseRecord, err error)
	IsCallerDeleted(ctx context.Context, caller sandbox.Caller) (bool, error)
	ListCallers(ctx context.Context, app, ownPrefix string) ([]string, error)
	CallerHoldings(ctx context.Context, app, id, ownTenant string) (sandbox.Holdings, error)

	// Verifications & disk readings.
	LatestVerification(ctx context.Context, backend, version, deniedHash string) (contained, disk bool, err error)
	LatestCredentialVerification(ctx context.Context, backend, version, deniedHash string) (bool, error)
	RecordVerification(ctx context.Context, v sandbox.Verification, deniedHash, operator string) error
	FreeDisk(ctx context.Context, backend string, maxAgeSeconds float64) (mib int64, known bool, err error)
	HasRecentDiskReading(ctx context.Context, backend string, ageSeconds float64) (bool, error)
	RecordDiskReading(ctx context.Context, backend string, freeMiB, totalMiB int64) error
}
