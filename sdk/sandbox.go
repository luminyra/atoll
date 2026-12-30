package atoll

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

// Template is a template that the caller may use, in its current version.
type Template struct {
	Name              string `json:"name"`
	Version           int    `json:"version"`
	CPU               int    `json:"cpu"`
	MemoryMiB         int    `json:"memory_mib"`
	DiskMiB           int    `json:"disk_mib"`
	DefaultTTLSeconds int64  `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64  `json:"max_ttl_seconds"`
	// Public sandboxes reach the public Internet; others only Domains.
	Public  bool     `json:"public"`
	Domains []string `json:"domains"`
	// Previews says that Sandbox.Preview works.
	Previews bool `json:"previews"`
	// Credentials are added to HTTPS requests of the sandbox outside of it, so
	// that programs in it send none of their own.
	Credentials []Credential `json:"credentials"`
}

// Credential says which requests of a sandbox atoll adds a header to.
type Credential struct {
	Name    string   `json:"name"`
	Host    string   `json:"host"`
	Methods []string `json:"methods"`
	Paths   []string `json:"paths"`
	// Header defaults to Authorization. Scheme is basic, bearer or empty for
	// a whole header value. The secret itself stays outside the sandbox.
	Header string `json:"header"`
	Scheme string `json:"scheme"`
}

// Templates returns the templates that the caller may use.
func (c *Client) Templates(ctx context.Context) ([]Template, error) {
	var out struct{ Templates []Template }
	err := c.call(ctx, http.MethodGet, "/templates", "", nil, &out, 0)
	return out.Templates, err
}

// State is that of a sandbox.
type State string

const (
	Queued   State = "queued"
	Starting State = "starting"
	Running  State = "running"
	Stopping State = "stopping"
	Ended    State = "ended"
)

// Info describes a sandbox.
type Info struct {
	ID       string `json:"id"`
	Template string `json:"template"`
	Version  int    `json:"version"`
	State    State  `json:"state"`
	// EndReason says why the sandbox ends or ended: stopped, expired,
	// failed, refused, missing, absent, revoked, operator, unreachable or
	// network_unenforced. Revoked means that the template's version was, or
	// that Ward deleted the caller.
	EndReason  string     `json:"end_reason"`
	CPU        int        `json:"cpu"`
	MemoryMiB  int        `json:"memory_mib"`
	DiskMiB    int        `json:"disk_mib"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	MaxExpires time.Time  `json:"max_expires_at"`
}

// Order asks for a sandbox.
type Order struct {
	Template string
	// TTL is how long the sandbox lives; zero takes the template's default.
	TTL time.Duration
	// Env is the environment of the sandbox. Never put secrets in it, in
	// commands or in files: whatever runs in the sandbox can read them.
	Env map[string]string
	// Key makes a creation that is repeated with it, also by another
	// process, return the first one's sandbox. Empty uses one of its own.
	// With a Key, Create never stops the sandbox: another process may use it.
	Key string
}

// Sandbox is a sandbox of the caller. It is safe for concurrent use.
type Sandbox struct {
	c  *Client
	id string
}

// Create asks for a sandbox and waits until it runs. When ctx ends first,
// or the sandbox does not come up, Create stops it, unless o.Key is set. That
// one stays until its TTL ends: call Create again with the same Key to get
// it, or find it with Sandboxes and stop it.
func (c *Client) Create(ctx context.Context, o Order) (*Sandbox, error) {
	var info Info
	in := struct {
		Template   string            `json:"template"`
		TTLSeconds int64             `json:"ttl_seconds,omitzero"`
		Env        map[string]string `json:"env,omitzero"`
	}{o.Template, seconds(o.TTL), o.Env}
	if err := c.call(ctx, http.MethodPost, "/leases", keyOr(o.Key), in, &info, 0); err != nil {
		return nil, err
	}
	s := c.Sandbox(info.ID)
	if err := s.ready(ctx, info); err != nil {
		if o.Key != "" {
			return nil, err
		}
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return nil, errors.Join(err, s.Stop(stop))
	}
	return s, nil
}

// seconds rounds up, so that a short duration does not become none.
func seconds(d time.Duration) int64 { return int64((d + time.Second - 1) / time.Second) }

func (s *Sandbox) ready(ctx context.Context, info Info) (err error) {
	// atoll answers once the sandbox runs. The pauses are for one that does not
	// know how to wait.
	for pause := time.Duration(0); ; pause = min(max(pause*3/2, 10*time.Millisecond), 2*time.Second) {
		switch info.State {
		case Running:
			return nil
		case Stopping, Ended:
			return fmt.Errorf("atoll: the sandbox did not start: %s", info.EndReason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		if err = s.c.call(ctx, http.MethodGet, s.path("?wait=30s"), "", nil, &info, 30*time.Second); err != nil {
			return err
		}
	}
}

// Sandbox returns the caller's sandbox of an ID, without asking atoll.
func (c *Client) Sandbox(id string) *Sandbox { return &Sandbox{c, id} }

// Sandboxes returns up to 100 of the caller's latest sandboxes, ended ones too.
func (c *Client) Sandboxes(ctx context.Context) ([]Info, error) {
	var out struct{ Leases []Info }
	err := c.call(ctx, http.MethodGet, "/leases", "", nil, &out, 0)
	return out.Leases, err
}

// ActiveSandboxes returns up to 100 of the caller's latest sandboxes that
// have not ended. Atoll v0.12.0 and later filter before applying the limit.
// If the server does not confirm the filter, the error matches
// errors.ErrUnsupported and no list is returned.
func (c *Client) ActiveSandboxes(ctx context.Context) ([]Info, error) {
	var out struct {
		Leases     []Info
		ActiveOnly bool `json:"active_only"`
	}
	if err := c.call(ctx, http.MethodGet, "/leases?active=true", "", nil, &out, 0); err != nil {
		return nil, err
	}
	if !out.ActiveOnly {
		return nil, fmt.Errorf("atoll: server did not confirm active lease filtering: %w", errors.ErrUnsupported)
	}
	return out.Leases, nil
}

// ID returns the sandbox's ID.
func (s *Sandbox) ID() string { return s.id }

func (s *Sandbox) path(rest string) string { return "/leases/" + url.PathEscape(s.id) + rest }

// Info returns the sandbox as it is now.
func (s *Sandbox) Info(ctx context.Context) (Info, error) {
	var out Info
	err := s.c.call(ctx, http.MethodGet, s.path(""), "", nil, &out, 0)
	return out, err
}

// Extend lets the sandbox live for ttl from now, up to its MaxExpires.
func (s *Sandbox) Extend(ctx context.Context, ttl time.Duration) (Info, error) {
	var out Info
	err := s.c.call(ctx, http.MethodPost, s.path("/extend"), "", map[string]int64{"ttl_seconds": seconds(ttl)}, &out, 0)
	return out, err
}

// Stop ends the sandbox with everything in it. It returns before the sandbox
// is gone.
func (s *Sandbox) Stop(ctx context.Context) error {
	return s.c.call(ctx, http.MethodDelete, s.path(""), "", nil, nil, 0)
}

// File is a file or directory of a sandbox.
type File struct {
	Path       string    `json:"path"`
	Dir        bool      `json:"dir"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

func (s *Sandbox) file(path string) string { return s.path("/files?path=" + url.QueryEscape(path)) }

// Upload atomically replaces a regular file at an absolute path, creating parent
// directories as needed. A failed transfer keeps the old contents. If the
// reply to the final rename is lost, the file may already have been replaced.
// The SDK does not retry uploads. Older servers without atomic replacement
// may leave a partial file after interruption.
func (s *Sandbox) Upload(ctx context.Context, path string, r io.Reader) error {
	length := int64(-1)
	switch v := r.(type) {
	case interface{ Len() int }:
		length = int64(v.Len())
	case *os.File:
		if i, err := v.Stat(); err == nil && i.Mode().IsRegular() {
			if at, err := v.Seek(0, io.SeekCurrent); err == nil && at <= i.Size() {
				length = i.Size() - at
			}
		}
	}
	if length == 0 {
		r = http.NoBody
	}
	res, err := s.c.send(ctx, http.MethodPut, s.file(path), "", "application/octet-stream", r, length)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Download returns the content of a file, which the caller closes. Reading
// fails when the file does not come whole.
func (s *Sandbox) Download(ctx context.Context, path string) (io.ReadCloser, error) {
	res, err := s.c.send(ctx, http.MethodGet, s.file(path), "", "", nil, -1)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// RealPath returns where a path leads, without any symbolic link. What does
// not exist yet is given beneath the directory that does. ErrNotFound is a
// link that leads nowhere. The answer is the sandbox's, and holds until
// something there changes a link.
func (s *Sandbox) RealPath(ctx context.Context, path string) (string, error) {
	var out struct{ Path string }
	err := s.c.call(ctx, http.MethodGet, s.path("/files/real?path="+url.QueryEscape(path)), "", nil, &out, 0)
	return out.Path, err
}

// Remove deletes a file.
func (s *Sandbox) Remove(ctx context.Context, path string) error {
	return s.c.call(ctx, http.MethodDelete, s.file(path), "", nil, nil, 0)
}

// Files returns what a directory holds, without what its directories hold.
func (s *Sandbox) Files(ctx context.Context, dir string) ([]File, error) {
	var out struct{ Files []File }
	err := s.c.call(ctx, http.MethodGet, s.path("/files/list?dir="+url.QueryEscape(dir)), "", nil, &out, 0)
	return out.Files, err
}
