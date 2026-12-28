package atoll

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"time"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	porthttp "github.com/luminyra/atoll/internal/port/http"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/writ"
)

// Thin white-box test compatibility shims delegating to internal layers.

const (
	maxEnvBytes    = sandbox.MaxEnvBytes
	maxWarm        = sandbox.MaxWarm
	maxList        = sandbox.MaxList
	maxPreviews    = sandbox.MaxPreviews
	maxCredentials = sandbox.MaxCredentials
	graceStarting  = sandbox.GraceStarting
	graceRunning   = sandbox.GraceRunning
	chunk          = sandbox.Chunk
	openPath       = sandbox.OpenPath
	previewPath    = sandbox.PreviewPath
	probeDomain    = sandbox.ProbeDomain
	leadsNowhere   = sandbox.LeadsNowhere
)

var ownAddresses = net.InterfaceAddrs

func syncTestHooks() {
	sandboxes.OwnAddresses = ownAddresses
}

type getLease struct {
	Token, ID string
	Wait      time.Duration
}

func (in getLease) Bearer() string { return in.Token }

type recordResult struct {
	Session crew.Session
	Ref     string
}

type resolveAbsent struct {
	ID                 string
	Checks             int
	Operator, Evidence string
}

type capped struct {
	r    io.Reader
	left int64
	over bool
}

func (c *capped) Read(p []byte) (int, error) {
	cr := sandbox.CappedReader{R: c.r, Left: c.left}
	cr.Over.Store(c.over)
	n, err := cr.Read(p)
	c.left, c.over = cr.Left, cr.Over.Load()
	return n, err
}

func refuse(cause error, text string) error {
	return sandbox.Refuse(normalizeInputError(cause), text)
}

func refused(err error) bool {
	return sandbox.IsRefusal(normalizeInputError(err))
}

func problem(err error) error {
	return porthttp.Problem(normalizeInputError(err))
}

func outcome(line string) string  { return sandbox.Outcome(line) }
func resolver(path string) string { return sandbox.Resolver(path) }
func digest(parts ...string) string {
	return sandbox.Digest(parts...)
}
func callerOf(ctx context.Context) Caller { return sandboxes.CallerOf(ctx) }

func (d Definition) validCredentials() error {
	return bridgeError(d.toDomain().ValidCredentials())
}

func (s *Service) authenticate(online bool) writ.Middleware {
	mw := s.svc().AuthenticateMiddleware(online)
	return func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		return bridgeError(mw(ctx, call, next))
	}
}

func (s *Service) endpoints() map[string]porthttp.Endpoint {
	return porthttp.Endpoints(s.svc())
}

func (s *Service) dispatched(id string) <-chan struct{} {
	return s.svc().Dispatched(id)
}

func (s *Service) pendingDispatches() int {
	return s.svc().PendingDispatches()
}

func (s *Service) credentials(list []Credential) ([]isle.Credential, error) {
	resolved, err := sandbox.ResolveCredentials(list, s.c.Credentials)
	if err != nil {
		return nil, bridgeError(err)
	}
	out := make([]isle.Credential, len(resolved))
	for i, c := range resolved {
		out[i] = isle.Credential{
			Name: c.Name, Host: c.Host, Methods: c.Methods, Paths: c.Paths, Header: c.Header, Value: c.Value,
		}
	}
	return out, nil
}

func (s *Service) undenied() ([]netip.Addr, error) {
	syncTestHooks()
	return s.svc().Undenied()
}

func (s *Service) probeNetwork(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	syncTestHooks()
	return bridgeError(s.svc().ProbeNetwork(ctx, add))
}

func (s *Service) probeDisk(ctx context.Context, add func(group, name string, passed bool, detail string)) {
	syncTestHooks()
	s.svc().ProbeDisk(ctx, add)
}

func (s *Service) probeCredentials(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	syncTestHooks()
	return bridgeError(s.svc().ProbeCredentials(ctx, add))
}

func (s *Service) reserveCommand(ctx context.Context, lease, key, hash string, timeout time.Duration) (Command, bool, error) {
	c, fresh, err := s.svc().ReserveCommand(ctx, lease, key, hash, timeout)
	return c, fresh, bridgeError(err)
}

// Preview test shims.
type previewSite struct{ scheme, host string }

func (p previewSite) toDomain() sandbox.PreviewSite {
	return sandbox.PreviewSite{Scheme: p.scheme, Host: p.host}
}

func (p previewSite) origin(id string) string { return p.toDomain().Origin(id) }

func (p previewSite) rewrite(r *httputil.ProxyRequest, to isle.Route, origin string, port int) {
	porthttp.RewritePreview(p.toDomain(), r, sandboxes.Route{URL: to.URL, Header: map[string][]string(to.Header)}, origin, port)
}

func (p previewSite) answer(res *http.Response, port int) {
	porthttp.RewritePreviewResponse(p.toDomain(), res, port)
}

func parsePreviewURL(s string) (previewSite, error) {
	site, err := sandbox.ParsePreviewURL(s)
	if err != nil {
		return previewSite{}, bridgeError(err)
	}
	return previewSite{scheme: site.Scheme, host: site.Host}, nil
}

func foreign(r *http.Request, origin string) bool { return porthttp.Foreign(r, origin) }
func dots(p string) bool                          { return porthttp.Dots(p) }
