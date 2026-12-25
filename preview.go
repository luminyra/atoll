package atoll

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Preview is a link to a program that listens in a sandbox, for a browser.
type Preview struct {
	ID   string `json:"id"`
	Port int    `json:"port"`
	// URL opens the preview for whoever has it, until it expires. Only the
	// answer to its creation has it: atoll keeps no more than a hash.
	URL     string    `json:"url,omitempty" db:"-"`
	Created time.Time `json:"created_at" db:"created_at"`
	Expires time.Time `json:"expires_at" db:"expires_at"`
}

const previewColumns = "id,port,created_at,expires_at"

const (
	defaultPreview = time.Hour
	// maxPreviews bounds the links of a sandbox that are open at once.
	maxPreviews = 20
)

// CheckPreviewURL returns an error, which matches isle.ErrInvalid, unless u can
// be Config.PreviewURL.
func CheckPreviewURL(u string) error {
	_, err := parsePreviewURL(u)
	return err
}

// previewSite is where previews are served: each at a name of its own beneath
// host.
type previewSite struct{ scheme, host string }

func (p previewSite) origin(id string) string { return p.scheme + "://" + id + "." + p.host }

func parsePreviewURL(s string) (previewSite, error) {
	u, err := url.Parse(s)
	if err != nil || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return previewSite{}, refuse(isle.ErrInvalid, "the preview URL must be like https://*.preview.example.com")
	}
	host, ok := strings.CutPrefix(strings.ToLower(u.Host), "*.")
	name := strings.TrimPrefix(strings.ToLower(u.Hostname()), "*.")
	if _, err := netip.ParseAddr(name); !ok || err == nil || name == "" || strings.ContainsAny(name, "*:") {
		return previewSite{}, refuse(isle.ErrInvalid, "the preview URL must be like https://*.preview.example.com")
	}
	local := name == "localhost" || strings.HasSuffix(name, ".localhost")
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return previewSite{}, refuse(isle.ErrInvalid, "the preview URL must be https, or http beneath localhost: links and pages would cross the network in the clear")
	}
	host = strings.TrimSuffix(host, map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
	return previewSite{u.Scheme, host}, nil
}

// Preview returns a link to a port of the caller's sandbox, for a ttl of up to
// a day; zero takes an hour. The template must allow it. Nothing needs to
// listen there yet.
func (s *Service) Preview(ctx context.Context, token, lease string, port int, ttl time.Duration) (Preview, error) {
	return s.cmd().preview.Handle(ctx, createPreview{Token: token, Lease: lease, Port: port, TTL: ttl})
}

// createPreview is the input of Preview.
type createPreview struct {
	Token, Lease string
	Port         int
	TTL          time.Duration
}

func (in createPreview) bearer() string { return in.Token }

func (in createPreview) Validate() error {
	if in.Port < 1 || in.Port > 65535 {
		return refuse(isle.ErrInvalid, "port must be 1 to 65535")
	}
	if in.TTL < 0 || in.TTL > 24*time.Hour {
		return refuse(isle.ErrInvalid, "ttl_seconds must be 1 to 86400")
	}
	return nil
}

type preview struct{ s *Service }

func (h preview) Handle(ctx context.Context, in createPreview) (Preview, error) {
	s := h.s
	l, err := s.live(ctx, in.Lease)
	if err != nil {
		return Preview{}, err
	}
	if s.site == nil {
		return Preview{}, refuse(isle.ErrUnsupported, "this atoll serves no previews")
	}
	v, err := s.versionOf(ctx, l)
	if err != nil {
		return Preview{}, err
	}
	if !v.Previews {
		return Preview{}, refuse(ErrDenied, "the template does not allow previews")
	}
	// The provider knows which ports are its own.
	if _, err := s.ports.Port(ctx, l.ExternalID, in.Port); err != nil {
		if errors.Is(err, isle.ErrInvalid) {
			return Preview{}, refuse(isle.ErrInvalid, "the port is one of the sandbox's own; use another")
		}
		return Preview{}, err
	}
	expires := time.Now().Add(cmp.Or(in.TTL, defaultPreview))
	if expires.After(l.MaxExpires) {
		expires = l.MaxExpires
	}
	id, secret := uuid.NewV4().String(), rand.Text()
	p, err := s.cmd().openPreview.Handle(ctx, openPreview{ID: id, Lease: l.ID, Port: in.Port, Hash: digest(id, secret), Expires: expires})
	p.URL = s.site.origin(id) + openPath + "?token=" + secret
	if err != nil {
		return Preview{}, err
	}
	return p, nil
}

// openPreview is the input of OpenPreview.
type openPreview struct {
	ID, Lease, Hash string
	Port            int
	Expires         time.Time
}

// opener records a preview in a transaction that locks its lease, which has no
// more of them than allowed. Those that expired go.
type opener struct{ s *Service }

func (h opener) Handle(ctx context.Context, in openPreview) (Preview, error) {
	db, args := h.s.db, cask.Args{"id": in.ID, "lease": in.Lease, "port": in.Port, "hash": in.Hash, "expires": in.Expires}
	if _, err := db.Get[string](ctx, "SELECT id FROM leases WHERE id=@lease FOR UPDATE", args); err != nil {
		return Preview{}, err
	}
	if _, err := db.Exec(ctx, "DELETE FROM previews WHERE lease_id=@lease AND expires_at<=now()", args); err != nil {
		return Preview{}, err
	}
	n, err := db.Get[int](ctx, "SELECT count(*) FROM previews WHERE lease_id=@lease", args)
	if err != nil {
		return Preview{}, err
	}
	if n >= maxPreviews {
		return Preview{}, refuse(ErrQuota, "the sandbox has too many previews; close one, or wait until one expires")
	}
	return db.Get[Preview](ctx, "INSERT INTO previews(id,lease_id,port,token_hash,expires_at) VALUES(@id,@lease,@port,@hash,@expires) RETURNING "+previewColumns, args)
}

// Previews returns the open previews of the caller's sandbox, without their
// URLs.
func (s *Service) Previews(ctx context.Context, token, lease string) ([]Preview, error) {
	return s.cmd().previews.Handle(ctx, listPreviews{Token: token, Lease: lease})
}

// listPreviews is the input of Previews.
type listPreviews struct{ Token, Lease string }

func (in listPreviews) bearer() string { return in.Token }

type previewList struct{ s *Service }

func (h previewList) Handle(ctx context.Context, in listPreviews) ([]Preview, error) {
	l, err := h.s.own(ctx, in.Lease)
	if err != nil {
		return nil, err
	}
	return h.s.db.List[Preview](ctx, "SELECT "+previewColumns+" FROM previews WHERE lease_id=@lease AND expires_at>now() ORDER BY created_at,id", cask.Args{"lease": l.ID})
}

// ClosePreview ends a preview of the caller's sandbox. Connections through it
// end within half a minute.
func (s *Service) ClosePreview(ctx context.Context, token, lease, id string) error {
	_, err := s.cmd().closePreview.Handle(ctx, closePreview{Token: token, Lease: lease, ID: id})
	return err
}

// closePreview is the input of ClosePreview.
type closePreview struct{ Token, Lease, ID string }

func (in closePreview) bearer() string { return in.Token }

type closer struct{ s *Service }

func (h closer) Handle(ctx context.Context, in closePreview) (struct{}, error) {
	l, err := h.s.own(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	_, err = h.s.db.Exec(ctx, "DELETE FROM previews WHERE id=@id AND lease_id=@lease", cask.Args{"id": in.ID, "lease": l.ID})
	return struct{}{}, err
}

// visitPreview is the input of Visit.
type visitPreview struct{ ID, Secret string }

// visited is a preview that a visitor may see, and its lease.
type visited struct {
	Port    int
	Expires time.Time
	Lease   lease
}

// visit finds the preview that a visitor's secret opens. ErrUnauthenticated
// says that there is none, no more or for another secret.
type visit struct{ s *Service }

func (h visit) Handle(ctx context.Context, in visitPreview) (visited, error) {
	type row struct {
		LeaseID   string
		Port      int
		ExpiresAt time.Time
	}
	args := cask.Args{"id": in.ID, "hash": digest(in.ID, in.Secret), "backend": h.s.backend}
	r, err := h.s.db.Get[row](ctx, "SELECT lease_id,port,expires_at FROM previews WHERE id=@id AND token_hash=@hash AND expires_at>now()", args)
	if errors.Is(err, cask.ErrNotFound) {
		return visited{}, ErrUnauthenticated
	}
	if err != nil {
		return visited{}, err
	}
	args["lease"] = r.LeaseID
	l, err := h.s.db.Get[lease](ctx, "SELECT "+columns+" FROM leases WHERE id=@lease AND backend=@backend", args)
	if errors.Is(err, cask.ErrNotFound) {
		return visited{}, ErrUnauthenticated
	}
	return visited{Port: r.Port, Expires: r.ExpiresAt, Lease: l}, err
}
