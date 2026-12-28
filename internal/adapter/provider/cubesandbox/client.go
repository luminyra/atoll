// Package cubesandbox adapts a private Tencent CubeSandbox deployment to Atoll.
package cubesandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/isle"
)

type Config struct {
	Origin, APIKey, ProxyOrigin, SandboxDomain, Owner, Revision, StateDir string
	Templates                                                             map[string]string // Digest-pinned Atoll image to immutable Cube template ID.
	OutputBytes                                                           int64
}

type Provider struct {
	*guestOps
	c           Config
	http        *http.Client
	stateDir    string
	outputBytes int64
}

var digestRef = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func domainOK(s string) bool {
	if len(s) > 253 {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !dnsLabel.MatchString(part) {
			return false
		}
	}
	return true
}
func originOK(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return false
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip.IsLoopback())
}
func fingerprint(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func New(c Config) (*Provider, error) {
	c.Origin = strings.TrimSuffix(c.Origin, "/")
	c.ProxyOrigin = strings.TrimSuffix(c.ProxyOrigin, "/")
	if !originOK(c.Origin) || !originOK(c.ProxyOrigin) || !domainOK(c.SandboxDomain) || !tokenOK(c.APIKey) || !isle.ValidID(c.Owner) || strings.TrimSpace(c.Revision) == "" || !filepath.IsAbs(c.StateDir) || len(c.Templates) == 0 || c.OutputBytes < 0 || c.OutputBytes == math.MaxInt64 {
		return nil, fmt.Errorf("%w: invalid CubeSandbox endpoint, identity, revision, private state directory or template map", isle.ErrInvalid)
	}
	for image, id := range c.Templates {
		if !digestRef.MatchString(image) || !isle.ValidID(id) {
			return nil, fmt.Errorf("%w: cube templates require digest-pinned images and immutable template IDs", isle.ErrInvalid)
		}
	}
	c.Templates = maps.Clone(c.Templates)
	if c.OutputBytes == 0 {
		c.OutputBytes = 64 << 20
	}
	// Defer filesystem access until the first allocation. Installations never
	// share credentials, even if two Cube clusters return identical sandbox IDs.
	p := &Provider{c: c, stateDir: filepath.Join(c.StateDir, fingerprint([]string{c.Origin, c.Owner})), outputBytes: c.OutputBytes, http: &http.Client{Transport: &http.Transport{IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 45 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	p.initGuest()
	return p, nil
}
func (c Config) Validate() error { _, err := New(c); return err }
func tokenOK(s string) bool {
	return len(s) > 0 && len(s) <= 8192 && !strings.ContainsFunc(s, func(r rune) bool { return r <= 32 || r >= 127 })
}
func (p *Provider) BackendID() string {
	return "cubesandbox:" + p.c.Origin + "#" + p.c.Owner + "/" + fingerprint(filepath.Clean(p.c.StateDir))[:16]
}
func (p *Provider) Version(ctx context.Context) (string, error) {
	var h struct{ Status string }
	if _, e := p.call(ctx, "GET", "/health", nil, &h); e != nil {
		return "", e
	}
	if h.Status != "ok" {
		return "", isle.ErrUnknown
	}
	// Version 2 requires controller-to-probe identity checks in atoll verify.
	return "cube/2/" + fingerprint([]any{p.c.Revision, p.c.ProxyOrigin, p.c.SandboxDomain, p.c.Templates}), nil
}
func (p *Provider) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{Isolation: "microvm", Network: "none", Commands: true, Background: true, Files: true, Extend: true, Egress: true, AutoDelete: true}, nil
}
func (p *Provider) call(ctx context.Context, method, path string, in, out any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, e := json.Marshal(in)
		if e != nil {
			return nil, e
		}
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, p.c.Origin+path, body)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+p.c.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r, e := p.http.Do(req)
	if e != nil {
		return nil, errors.Join(isle.ErrUnknown, e)
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		return nil, fmt.Errorf("CubeAPI HTTP %d: %w", r.StatusCode, isle.StatusError(r.StatusCode))
	}
	if out != nil {
		const max = 4 << 20
		b, e := io.ReadAll(io.LimitReader(r.Body, max+1))
		if e != nil || len(b) > max || json.Unmarshal(b, out) != nil {
			return nil, fmt.Errorf("%w: invalid CubeAPI response", isle.ErrUnknown)
		}
	}
	return r.Header, nil
}

type leaseRecord struct {
	ID, Request, Image, Template, TrafficToken, EnvdToken string
	CPU, Memory                                           int
	Expires                                               time.Time
}

func (p *Provider) ensureDir() error {
	for _, dir := range []string{p.c.StateDir, p.stateDir} {
		if e := os.MkdirAll(dir, 0700); e != nil {
			return e
		}
		st, e := os.Lstat(dir)
		if e != nil {
			return e
		}
		if !st.IsDir() || st.Mode().Perm()&0022 != 0 || dir == p.stateDir && st.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("CubeSandbox state directory must be operator-owned and protected against other writers; keep its lease subdirectory private (0700)")
		}
	}
	return nil
}
func (p *Provider) record(id string) (leaseRecord, error) {
	var r leaseRecord
	if !dnsLabel.MatchString(id) {
		return r, isle.ErrInvalid
	}
	b, e := os.ReadFile(filepath.Join(p.stateDir, id+".json"))
	if errors.Is(e, os.ErrNotExist) {
		return r, isle.ErrMissing
	}
	if e != nil {
		return r, e
	}
	if json.Unmarshal(b, &r) != nil || r.ID != id || !isle.ValidID(r.Request) || !tokenOK(r.TrafficToken) || r.Expires.IsZero() {
		return r, isle.ErrUnknown
	}
	return r, nil
}
func (p *Provider) save(r leaseRecord) error {
	if err := p.ensureDir(); err != nil {
		return err
	}
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	return p.writeState(filepath.Join(p.stateDir, r.ID+".json"), append(b, '\n'), os.Rename)
}

// Stage the complete record on the same filesystem before publishing its name.
func (p *Provider) writeState(path string, data []byte, publish func(string, string) error) error {
	f, e := os.CreateTemp(p.stateDir, ".lease-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	e = errors.Join(e, f.Close())
	if e != nil {
		return e
	}
	if err := publish(f.Name(), path); err != nil {
		return err
	}
	return p.syncDir()
}

func (p *Provider) syncDir() error {
	dir, err := os.Open(p.stateDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
func (p *Provider) forget(id string) error {
	e := os.Remove(filepath.Join(p.stateDir, id+".json"))
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	return e
}

// POST /sandboxes has no idempotency key. Record intent before sending it so
// another controller cannot retry while the first result is still invisible.
func (p *Provider) pendingPath(request string) string {
	return filepath.Join(p.stateDir, ".pending-"+request)
}

func (p *Provider) markPending(request string, expires time.Time) error {
	err := p.writePending(request, expires, os.Link)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: a previous Cube creation has an uncertain result for request %s", isle.ErrUnknown, request)
	}
	return err
}

func (p *Provider) writePending(request string, expires time.Time, publish func(string, string) error) error {
	return p.writeState(p.pendingPath(request), []byte(strconv.FormatInt(expires.Unix(), 10)+"\n"), publish)
}

var errDamagedPending = errors.New("damaged Cube pending record")

func deadlineFromLabel(raw string) (time.Time, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return time.Unix(n, 0), err == nil && n > 0 && strconv.FormatInt(n, 10) == raw
}

func (p *Provider) readPending(request string) (time.Time, error) {
	b, err := os.ReadFile(p.pendingPath(request))
	if err != nil {
		return time.Time{}, err
	}
	// Older controllers wrote directly to the final name. Even a partial run
	// of digits looks like an expired deadline without the terminating newline.
	raw, complete := strings.CutSuffix(string(b), "\n")
	if expires, ok := deadlineFromLabel(raw); complete && ok {
		return expires, nil
	}
	return time.Time{}, fmt.Errorf("%w: %w for request %s; verify the original deadline (see deploy/cubesandbox.md)", isle.ErrUnknown, errDamagedPending, request)
}
