package sandboxes

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/conc"
	"github.com/luminyra/writ"
)

// Config configures the sandboxes application service.
type Config struct {
	BackendID       string
	Identity        Identity
	Provider        Provider
	Store           Store
	Auditor         Auditor
	Sessions        Sessions
	Hosts           []netip.Prefix
	NoPublicAddress bool
	Local           bool
	ProbeImage      string
	PreviewURL      string
	PreviewMode     string
	Credentials     map[string]string
	WarmFor         time.Duration
	Limits          sandbox.Limits
	Disk            sandbox.Disk
	ReadStorage     func(context.Context) (totalMiB, freeMiB int64, err error)
	Parallel        int
	Layers          []writ.Layer
	Observer        Observer

	// Optional overrides for testability / facade live sync.
	VersionCache    VersionCache
	OnDispatchState func(open bool)
}

type memoryVersionCache struct {
	mu    sync.Mutex
	value string
	at    time.Time
}

func (m *memoryVersionCache) Get(maxAge time.Duration) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.value != "" && time.Since(m.at) < maxAge {
		return m.value, true
	}
	return "", false
}

func (m *memoryVersionCache) Set(v string) {
	m.mu.Lock()
	m.value, m.at = v, time.Now()
	m.mu.Unlock()
}

func (m *memoryVersionCache) Reset() {
	m.mu.Lock()
	m.value, m.at = "", time.Time{}
	m.mu.Unlock()
}

// Service coordinates all sandbox write commands (via writ.Command) and pure
// Queries read methods.
type Service struct {
	c          Config
	backend    string
	denied     []netip.Prefix
	deniedHash string
	site       *sandbox.PreviewSite
	version    VersionCache

	once    sync.Once
	cases   commands
	queries Queries

	queue queue
}

// New validates configuration, checks backend capabilities, binds the
// controller in Store, and returns a ready Service.
func New(ctx context.Context, c Config) (*Service, error) {
	if c.Identity == nil {
		return nil, sandbox.ErrInvalid
	}
	if err := sandbox.CheckHosts(c.Hosts, c.NoPublicAddress); err != nil {
		return nil, err
	}
	s, err := NewUnbound(c)
	if err != nil {
		return nil, err
	}
	caps, err := c.Provider.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !caps.Background || !caps.Files || !caps.Extend || !caps.Egress || len(c.Credentials) > 0 && !caps.Credentials {
		return nil, sandbox.ErrUnsupported
	}
	if _, err := s.cmd().bind.Handle(ctx, bindController{}); err != nil {
		return nil, err
	}
	return s, nil
}

// NewUnbound constructs a Service without checking capabilities or binding the
// controller. Used by OpenOperator and tests.
func NewUnbound(c Config) (*Service, error) {
	if c.Store == nil || c.Provider == nil {
		return nil, sandbox.ErrInvalid
	}
	c.Limits.Fill()
	if c.Parallel < 1 {
		c.Parallel = 8
	}
	if c.WarmFor <= 0 {
		c.WarmFor = 30 * time.Minute
	}
	if c.ProbeImage == "" {
		c.ProbeImage = sandbox.DefaultProbeImage
	}
	vc := c.VersionCache
	if vc == nil {
		vc = &memoryVersionCache{}
	}
	s := &Service{c: c, version: vc}
	s.queue.ids = make(chan string, 1024)
	if c.PreviewURL != "" {
		site, err := sandbox.ParsePreviewURL(c.PreviewURL)
		if err != nil {
			return nil, err
		}
		if !c.Provider.SupportsPorts() {
			return nil, sandbox.ErrUnsupported
		}
		s.site = &site
	}
	denied, deniedHash, err := sandbox.DeniedNetworks(c.Hosts)
	if err != nil {
		return nil, err
	}
	s.denied, s.deniedHash = denied, deniedHash
	if err := s.identify(); err != nil {
		return nil, err
	}
	s.queries = Queries{s: s}
	return s, nil
}

// NewBare creates a minimal Service for unit tests that only exercise
// validation, authentication, or host/preview helpers without a database or
// provider.
func NewBare(c Config, denied []netip.Prefix, site *sandbox.PreviewSite) *Service {
	c.Limits.Fill()
	if c.Parallel < 1 {
		c.Parallel = 8
	}
	if c.WarmFor <= 0 {
		c.WarmFor = 30 * time.Minute
	}
	if c.ProbeImage == "" {
		c.ProbeImage = sandbox.DefaultProbeImage
	}
	vc := c.VersionCache
	if vc == nil {
		vc = &memoryVersionCache{}
	}
	s := &Service{c: c, denied: denied, site: site, version: vc}
	s.queue.ids = make(chan string, 1024)
	s.queries = Queries{s: s}
	return s
}

// OpenOperator verifies the existing controller binding without mutating it.
func OpenOperator(ctx context.Context, c Config) (*Service, error) {
	s, err := NewUnbound(c)
	if err != nil {
		return nil, err
	}
	stored, err := c.Store.ControllerBinding(ctx)
	if err != nil {
		return nil, err
	}
	if stored != s.backend {
		return nil, sandbox.ErrBackend
	}
	return s, nil
}

// Queries returns the pure read-side CQS handle of s.
func (s *Service) Queries() *Queries { return &s.queries }

// Backend returns the controller's canonical backend identifier.
func (s *Service) Backend() string { return s.backend }

// DeniedHash returns the digest of the controller's denied network set.
func (s *Service) DeniedHash() string { return s.deniedHash }

// Denied returns the controller's denied networks.
func (s *Service) Denied() []netip.Prefix { return s.denied }

// PreviewSite returns the configured preview site, or nil without previews.
func (s *Service) PreviewSite() *sandbox.PreviewSite { return s.site }

// PreviewMode reports the configured edge exposure without disclosing any
// link secret. It is used by the lease API so clients can choose the right
// control surface while the visit is still authorized by this service.
func (s *Service) PreviewMode() string {
	if s.c.PreviewMode == "" {
		if s.site == nil {
			return "disabled"
		}
		return "integrated"
	}
	return s.c.PreviewMode
}

// Limits returns the configured tenant and machine limits.
func (s *Service) Limits() sandbox.Limits { return s.c.Limits }

func (s *Service) identify() error {
	target := s.c.BackendID
	if id, ok := s.c.Provider.BackendID(); ok {
		target = id + "|" + target
	} else if strings.TrimSpace(target) == "" {
		return sandbox.ErrInvalid
	}
	s.backend = target
	return nil
}

func (s *Service) record(ctx context.Context, operator, action, kind, id string, attrs map[string]any) error {
	if s.c.Auditor == nil {
		return nil
	}
	return s.c.Auditor.Record(ctx, operator, action, kind, id, attrs)
}

func (s *Service) own(ctx context.Context, id string) (sandbox.LeaseRecord, error) {
	return s.c.Store.OwnLease(ctx, id, callerOf(ctx), s.backend)
}

func (s *Service) live(ctx context.Context, id string) (l sandbox.LeaseRecord, err error) {
	if err := poll(ctx, sandbox.HeldFor, func() (bool, error) {
		l, err = s.own(ctx, id)
		return !l.Held(time.Now()), err
	}); err != nil {
		return l, err
	}
	if !l.Usable(time.Now()) {
		return l, sandbox.Refuse(sandbox.ErrStale, "the sandbox is "+l.Public().State)
	}
	err = s.c.Store.TouchLeaseUsed(ctx, id)
	return l, err
}

func (s *Service) egress(v sandbox.Version) sandbox.Egress {
	return v.Egress(s.denied)
}

func (s *Service) spec(v sandbox.Version, credentials []sandbox.ResolvedCredential) sandbox.Spec {
	policy := s.egress(v)
	return sandbox.Spec{
		Template: v.Template, Image: v.Image, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB,
		Egress: &policy, Credentials: credentials,
	}
}

func (s *Service) credentials(list []sandbox.Credential) ([]sandbox.ResolvedCredential, error) {
	return sandbox.ResolveCredentials(list, s.c.Credentials)
}

// each calls fn for every item, some at a time, and joins the failures.
func (s *Service) each(ctx context.Context, n int, fn func(context.Context, int) error) error {
	indices := make([]int, n)
	for i := range indices {
		indices[i] = i
	}
	var mu sync.Mutex
	var failures []error
	err := conc.Parallel{Limit: s.c.Parallel}.ForEach(ctx, indices, func(ctx context.Context, i int) error {
		ctx, cancel := context.WithTimeout(ctx, sandbox.LeaseTimeout)
		defer cancel()
		if err := fn(ctx, i); err != nil {
			mu.Lock()
			failures = append(failures, err)
			mu.Unlock()
		}
		return nil
	})
	return errors.Join(append(failures, err)...)
}
