package cubesandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/islecompat"
	"github.com/luminyra/isle"
)

const expiryLabel = "atoll-initial-expiry"

type sandboxInfo struct {
	SandboxID, TemplateID, State, ErrorReason string
	Metadata                                  map[string]string
	CPUCount, MemoryMB                        int
	CPUMilli                                  *int
	AllowInternetAccess                       *bool
	Network                                   *struct {
		AllowPublicTraffic *bool
		AllowOut, DenyOut  []string
		RulesPresent       bool
	}
	Lifecycle *struct {
		OnTimeout  string
		AutoResume bool
	}
}

func (p *Provider) owned(ctx context.Context, id string) (sandboxInfo, error) {
	var s sandboxInfo
	if !dnsLabel.MatchString(id) {
		return s, isle.ErrInvalid
	}
	_, e := p.call(ctx, "GET", "/sandboxes/"+id, nil, &s)
	if e != nil {
		return s, e
	}
	if s.SandboxID != id {
		return s, isle.ErrUnknown
	}
	if s.Metadata[isle.OwnerLabel] != p.c.Owner || !isle.ValidID(s.Metadata[isle.RequestLabel]) {
		return s, isle.ErrMissing
	}
	return s, nil
}
func (s sandboxInfo) validPolicy() bool {
	n := s.Network
	return s.AllowInternetAccess != nil && !*s.AllowInternetAccess && n != nil && n.AllowPublicTraffic != nil && !*n.AllowPublicTraffic && len(n.AllowOut) == 0 && slices.Contains(n.DenyOut, "0.0.0.0/0") && !n.RulesPresent
}
func (s sandboxInfo) fits(r leaseRecord) bool {
	return s.SandboxID == r.ID && s.TemplateID == r.Template && s.Metadata[isle.RequestLabel] == r.Request && s.CPUCount == r.CPU && (s.CPUMilli == nil || int64(*s.CPUMilli) == int64(r.CPU)*1000) && s.MemoryMB == r.Memory && s.Lifecycle != nil && s.Lifecycle.OnTimeout == "kill" && !s.Lifecycle.AutoResume
}
func (p *Provider) checked(ctx context.Context, id string) (leaseRecord, error) {
	s, e := p.owned(ctx, id)
	if e != nil {
		return leaseRecord{}, e
	}
	r, e := p.record(id)
	if e != nil {
		return r, e
	}
	if !s.validPolicy() || !s.fits(r) {
		return r, isle.ErrUnenforced
	}
	if !time.Now().Before(r.Expires) || s.State != "running" {
		return r, isle.ErrDenied
	}
	return r, nil
}
func (p *Provider) CheckEgress(ctx context.Context, id string, e isle.Egress) error {
	if e.Public || len(e.Allow) > 0 {
		return isle.ErrUnsupported
	}
	_, err := p.checked(ctx, id)
	return err
}
func (p *Provider) guestRequest(ctx context.Context, id, method, path string, q url.Values, body io.Reader) (*http.Request, error) {
	r, e := p.checked(ctx, id)
	if e != nil {
		return nil, e
	}
	u, _ := url.Parse(p.c.ProxyOrigin)
	u.Path = path
	u.RawQuery = q.Encode()
	req, e := http.NewRequestWithContext(ctx, method, u.String(), body)
	if e != nil {
		return nil, e
	}
	req.Host = "49983-" + id + "." + p.c.SandboxDomain
	req.Header.Set("e2b-traffic-access-token", r.TrafficToken)
	req.Header.Set("cube-traffic-access-token", r.TrafficToken)
	if r.EnvdToken != "" {
		req.Header.Set("X-Access-Token", r.EnvdToken)
	}
	return req, nil
}

func (p *Provider) MicroVMProbeEndpoint(ctx context.Context, id string) (netip.AddrPort, error) {
	var zero netip.AddrPort
	r, e := p.checked(ctx, id)
	if e != nil {
		return zero, e
	}
	if !strings.HasPrefix(r.Request, "atoll-probe-") {
		return zero, isle.ErrDenied
	}
	var endpoint struct {
		SandboxID, Mode, Endpoint, HostIP string
		HostPort, ContainerPort           int
	}
	if _, e = p.call(ctx, "GET", "/sandboxes/"+id+"/exposed-ports/39981", nil, &endpoint); e != nil {
		return zero, e
	}
	ep, e := netip.ParseAddrPort(endpoint.Endpoint)
	ip, e2 := netip.ParseAddr(endpoint.HostIP)
	if e != nil || e2 != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ep.Addr() != ip || ep.Port() == 0 || int(ep.Port()) != endpoint.HostPort || endpoint.SandboxID != id || endpoint.ContainerPort != 39981 || endpoint.Mode != "host_port" {
		return zero, isle.ErrUnknown
	}
	return ep, nil
}

func (p *Provider) instance(s sandboxInfo) (isle.Instance, error) {
	x := isle.Instance{ID: s.SandboxID, Request: s.Metadata[isle.RequestLabel], State: isle.StateFailed}
	r, e := p.record(s.SandboxID)
	if errors.Is(e, isle.ErrMissing) {
		return x, nil
	}
	if e != nil {
		return x, e
	}
	if !r.Expires.After(time.Now()) || !s.validPolicy() || !s.fits(r) {
		return x, nil
	}
	switch s.State {
	case "running":
		x.State = isle.StateRunning
	case "paused", "pausing":
		x.State = isle.StatePaused
	case "unknown":
		if s.ErrorReason == "" {
			x.State = isle.StatePending
		}
	}
	return x, nil
}
func (p *Provider) Get(ctx context.Context, id string) (isle.Instance, error) {
	s, e := p.owned(ctx, id)
	if e != nil {
		return isle.Instance{}, e
	}
	return p.instance(s)
}
func (p *Provider) list(ctx context.Context, request string) ([]sandboxInfo, error) {
	f := url.Values{isle.OwnerLabel: {p.c.Owner}}
	if request != "" {
		f.Set(isle.RequestLabel, request)
	}
	q := url.Values{"metadata": {f.Encode()}, "state": {"running,paused,pausing,unknown"}, "limit": {"100"}}
	var out []sandboxInfo
	seen := map[string]bool{}
	for {
		var page []sandboxInfo
		h, e := p.call(ctx, "GET", "/v2/sandboxes?"+q.Encode(), nil, &page)
		if e != nil {
			return nil, e
		}
		for _, s := range page {
			if s.Metadata[isle.OwnerLabel] == p.c.Owner && (request == "" || s.Metadata[isle.RequestLabel] == request) && isle.ValidID(s.Metadata[isle.RequestLabel]) && dnsLabel.MatchString(s.SandboxID) {
				out = append(out, s)
			}
		}
		cursor := h.Get("X-Next-Token")
		if cursor == "" {
			return out, nil
		}
		if seen[cursor] || len(seen) > 10000 {
			return nil, isle.ErrUnknown
		}
		seen[cursor] = true
		q.Set("nextToken", cursor)
	}
}
func (p *Provider) FindByRequest(ctx context.Context, request string) (isle.Instance, error) {
	if !isle.ValidID(request) {
		return isle.Instance{}, isle.ErrInvalid
	}
	ss, e := p.list(ctx, request)
	if e != nil {
		return isle.Instance{}, e
	}
	if len(ss) == 0 {
		if _, err := p.readPending(request); err == nil {
			return isle.Instance{}, isle.ErrUnknown
		} else if !errors.Is(err, os.ErrNotExist) {
			return isle.Instance{}, err
		}
		return isle.Instance{}, isle.ErrMissing
	}
	if len(ss) != 1 {
		return isle.Instance{}, isle.ErrUnknown
	}
	return p.Get(ctx, ss[0].SandboxID)
}
func secondsLeft(until time.Time) (int64, error) {
	left := time.Until(until)
	if left <= 0 || left/time.Second >= 1<<31-1 {
		return 0, isle.ErrInvalid
	}
	return int64((left + time.Second - 1) / time.Second), nil
}
func (p *Provider) ValidateTemplate(image string, cpu, memoryMiB int) error {
	if _, ok := p.c.Templates[image]; !ok {
		return fmt.Errorf("%w: no Cube template for the pinned image", isle.ErrInvalid)
	}
	// Cube reports millicores and MiB as signed 32-bit values. CubeMaster
	// checks boot/max bounds and memory increments relative to the template.
	if cpu < 1 || cpu > math.MaxInt32/1000 || memoryMiB < 128 || memoryMiB > math.MaxInt32 {
		return fmt.Errorf("%w: CPU or memory outside Cube resource range", isle.ErrInvalid)
	}
	return nil
}
func (p *Provider) Create(ctx context.Context, s isle.Spec) (isle.Instance, error) {
	var zero isle.Instance
	c, _ := p.Capabilities(ctx)
	if e := islecompat.Validate(s, c); e != nil {
		return zero, e
	}
	if s.Egress == nil || s.Egress.Public || len(s.Egress.Allow) > 0 || s.DiskMiB != 0 {
		return zero, isle.ErrUnsupported
	}
	if e := p.ValidateTemplate(s.Image, s.CPU, s.MemoryMiB); e != nil {
		return zero, e
	}
	template := p.c.Templates[s.Image]
	seconds, e := secondsLeft(s.Expires)
	if e != nil {
		return zero, e
	}
	if e = p.ensureDir(); e != nil {
		return zero, e
	}
	release, e := p.lock(ctx, "request:"+s.Request)
	if e != nil {
		return zero, e
	}
	defer release()
	ss, e := p.list(ctx, s.Request)
	if e != nil {
		return zero, e
	}
	if len(ss) > 0 {
		return zero, fmt.Errorf("%w: this request already has a Cube sandbox", isle.ErrUnknown)
	}
	in := map[string]any{"templateID": template, "cpuCount": s.CPU, "memoryMB": s.MemoryMiB, "timeout": seconds, "envVars": s.Env, "metadata": map[string]string{isle.OwnerLabel: p.c.Owner, isle.RequestLabel: s.Request, isle.TemplateLabel: s.Template, expiryLabel: strconv.FormatInt(s.Expires.Unix(), 10)}, "allow_internet_access": false, "network": map[string]any{"allowPublicTraffic": false, "denyOut": []string{"0.0.0.0/0"}}, "lifecycle": map[string]any{"onTimeout": "kill", "autoResume": false}, "restartPolicy": "Never"}
	if len(s.Env) == 0 {
		delete(in, "envVars")
	}
	var created struct{ SandboxID, TemplateID, TrafficAccessToken, EnvdAccessToken string }
	if e = p.markPending(s.Request, s.Expires); e != nil {
		return zero, e
	}
	if _, e = p.call(ctx, "POST", "/sandboxes", in, &created); e != nil {
		if errors.Is(e, isle.ErrInvalid) || errors.Is(e, isle.ErrDenied) || errors.Is(e, isle.ErrMissing) {
			_ = os.Remove(p.pendingPath(s.Request))
		}
		return zero, e
	}
	if !dnsLabel.MatchString(created.SandboxID) {
		return zero, isle.ErrUnknown
	}
	r := leaseRecord{ID: created.SandboxID, Request: s.Request, Image: s.Image, Template: template, CPU: s.CPU, Memory: s.MemoryMiB, Expires: s.Expires, TrafficToken: created.TrafficAccessToken, EnvdToken: created.EnvdAccessToken}
	actual, e := p.owned(ctx, r.ID)
	if e != nil || actual.Metadata[isle.RequestLabel] != s.Request {
		return zero, fmt.Errorf("%w: could not confirm ownership of new sandbox", isle.ErrUnknown)
	}
	if !actual.validPolicy() || !actual.fits(r) || created.TemplateID != template || !tokenOK(r.TrafficToken) || r.EnvdToken != "" && !tokenOK(r.EnvdToken) {
		e = fmt.Errorf("%w: Cube allocation did not confirm template, resources, private traffic token, lifecycle or offline policy", isle.ErrUnenforced)
	} else {
		e = p.save(r)
	}
	if e != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if cleanup := p.delete(clean, r.ID); cleanup != nil && !errors.Is(cleanup, isle.ErrMissing) {
			return zero, fmt.Errorf("%w: Cube create failed (%v), rollback for %s failed: %v", isle.ErrUnknown, e, r.ID, cleanup)
		}
		// DELETE may have been accepted before the VM disappeared. Require a
		// direct 404, and retain the intent when we cannot confirm the outcome.
		if _, check := p.call(clean, "GET", "/sandboxes/"+r.ID, nil, nil); !errors.Is(check, isle.ErrMissing) {
			return zero, fmt.Errorf("%w: Cube create failed (%v), absence of %s after rollback unconfirmed", isle.ErrUnknown, e, r.ID)
		}
		return zero, e
	}
	if e = os.Remove(p.pendingPath(s.Request)); e != nil {
		return zero, errors.Join(isle.ErrUnknown, e)
	}
	return p.instance(actual)
}

func (p *Provider) Delete(ctx context.Context, id string) error {
	if !dnsLabel.MatchString(id) {
		return isle.ErrInvalid
	}
	release, e := p.lock(ctx, id)
	if e != nil {
		return e
	}
	defer release()
	return p.delete(ctx, id)
}
func (p *Provider) delete(ctx context.Context, id string) error {
	_, e := p.owned(ctx, id)
	if e == nil {
		_, e = p.call(ctx, "DELETE", "/sandboxes/"+id, nil, nil)
	}
	if errors.Is(e, isle.ErrMissing) {
		return errors.Join(e, p.forget(id))
	}
	if e != nil {
		return e
	}
	return p.forget(id)
}
func (p *Provider) Extend(ctx context.Context, id string, until time.Time) error {
	if !dnsLabel.MatchString(id) {
		return isle.ErrInvalid
	}
	release, e := p.lock(ctx, id)
	if e != nil {
		return e
	}
	defer release()
	r, e := p.checked(ctx, id)
	if e != nil {
		return e
	}
	secs, e := secondsLeft(until)
	if e != nil {
		return e
	}
	if !until.After(r.Expires) {
		return nil
	}
	if _, e = p.call(ctx, "POST", "/sandboxes/"+id+"/timeout", map[string]int64{"timeout": secs}, nil); e != nil {
		return e
	}
	r.Expires = until
	return p.save(r)
}
func (p *Provider) Reap(ctx context.Context) error {
	ss, e := p.list(ctx, "")
	if e != nil {
		return e
	}
	var errs []error
	// Only a unique owned allocation can attest the original deadline.
	observed := make(map[string]string, len(ss))
	for _, s := range ss {
		request := s.Metadata[isle.RequestLabel]
		if _, duplicate := observed[request]; duplicate {
			observed[request] = ""
		} else {
			observed[request] = s.Metadata[expiryLabel]
		}
		if e = p.reapOne(ctx, s); e != nil && !errors.Is(e, isle.ErrMissing) {
			errs = append(errs, e)
		}
	}
	entries, e := os.ReadDir(p.stateDir)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		errs = append(errs, e)
	}
	for _, entry := range entries {
		if req, ok := strings.CutPrefix(entry.Name(), ".pending-"); ok && isle.ValidID(req) {
			initial, seen := observed[req]
			if err := p.reapPending(ctx, req, initial, seen); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !dnsLabel.MatchString(id) {
			continue
		}
		r, e := p.record(id)
		if e != nil || time.Now().Before(r.Expires) {
			continue
		}
		if _, e = p.owned(ctx, id); errors.Is(e, isle.ErrMissing) {
			if e = p.forget(id); e != nil {
				errs = append(errs, e)
			}
		}
	}
	return errors.Join(errs...)
}

// Serialize with Create so cleanup cannot unlink a newly published intent.
func (p *Provider) reapPending(ctx context.Context, request, initial string, seen bool) error {
	release, err := p.lock(ctx, "request:"+request)
	if err != nil {
		return err
	}
	defer release()
	expires, err := p.readPending(request)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, errDamagedPending) && seen {
		if deadline, ok := deadlineFromLabel(initial); ok {
			return p.writePending(request, deadline, os.Rename)
		}
	}
	if err != nil || seen || time.Since(expires) <= 5*time.Minute {
		return err
	}
	if err := os.Remove(p.pendingPath(request)); err != nil {
		return err
	}
	return p.syncDir()
}

func (p *Provider) reapOne(ctx context.Context, s sandboxInfo) error {
	release, e := p.lock(ctx, s.SandboxID)
	if e != nil {
		return e
	}
	defer release()
	r, e := p.record(s.SandboxID)
	if errors.Is(e, isle.ErrMissing) {
		initial, ok := deadlineFromLabel(s.Metadata[expiryLabel])
		if !ok {
			return isle.ErrUnknown
		}
		r.Expires = initial
	} else if e != nil {
		return e
	}
	if time.Now().Before(r.Expires) {
		return nil
	}
	return p.delete(ctx, s.SandboxID)
}
