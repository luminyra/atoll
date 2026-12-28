package sandboxes

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"time"
	"uuid"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Preview creates a preview link to a port of the caller's sandbox.
func (s *Service) Preview(ctx context.Context, token, lease string, port int, ttl time.Duration) (sandbox.Preview, error) {
	return s.cmd().preview.Handle(ctx, createPreview{Token: token, Lease: lease, Port: port, TTL: ttl})
}

type createPreview struct {
	Token, Lease string
	Port         int
	TTL          time.Duration
}

func (in createPreview) Bearer() string { return in.Token }

func (in createPreview) Validate() error {
	if in.Port < 1 || in.Port > 65535 {
		return sandbox.Refuse(sandbox.ErrInvalid, "port must be 1 to 65535")
	}
	if in.TTL < 0 || in.TTL > 24*time.Hour {
		return sandbox.Refuse(sandbox.ErrInvalid, "ttl_seconds must be 1 to 86400")
	}
	return nil
}

type preview struct{ s *Service }

func (h preview) Handle(ctx context.Context, in createPreview) (sandbox.Preview, error) {
	s := h.s
	l, err := s.live(ctx, in.Lease)
	if err != nil {
		return sandbox.Preview{}, err
	}
	if s.site == nil {
		return sandbox.Preview{}, sandbox.Refuse(sandbox.ErrUnsupported, "this atoll serves no previews")
	}
	v, err := s.c.Store.GetTemplateVersion(ctx, l.Template, l.Version)
	if err != nil {
		return sandbox.Preview{}, err
	}
	if !v.Previews {
		return sandbox.Preview{}, sandbox.Refuse(sandbox.ErrDenied, "the template does not allow previews")
	}
	if _, err := s.c.Provider.Port(ctx, l.ExternalID, in.Port); err != nil {
		if errors.Is(err, sandbox.ErrInvalid) {
			return sandbox.Preview{}, sandbox.Refuse(sandbox.ErrInvalid, "the port is one of the sandbox's own; use another")
		}
		return sandbox.Preview{}, err
	}
	expires := time.Now().Add(cmp.Or(in.TTL, sandbox.DefaultPreview))
	if expires.After(l.MaxExpires) {
		expires = l.MaxExpires
	}
	id, secret := uuid.NewV4().String(), rand.Text()
	p, err := s.cmd().openPreview.Handle(ctx, openPreview{
		ID: id, Lease: l.ID, Port: in.Port, Hash: sandbox.Digest(id, secret), Expires: expires,
	})
	p.URL = s.site.Origin(id) + sandbox.OpenPath + "?token=" + secret
	if err != nil {
		return sandbox.Preview{}, err
	}
	return p, nil
}

type openPreview struct {
	ID, Lease, Hash string
	Port            int
	Expires         time.Time
}

type opener struct{ s *Service }

func (h opener) Handle(ctx context.Context, in openPreview) (sandbox.Preview, error) {
	return h.s.c.Store.OpenPreview(ctx, in.ID, in.Lease, in.Port, in.Hash, in.Expires, sandbox.MaxPreviews)
}

// ClosePreview ends a preview of the caller's sandbox.
func (s *Service) ClosePreview(ctx context.Context, token, lease, id string) error {
	_, err := s.cmd().closePreview.Handle(ctx, closePreview{Token: token, Lease: lease, ID: id})
	return err
}

type closePreview struct{ Token, Lease, ID string }

func (in closePreview) Bearer() string { return in.Token }

type closer struct{ s *Service }

func (h closer) Handle(ctx context.Context, in closePreview) (struct{}, error) {
	l, err := h.s.own(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.c.Store.ClosePreview(ctx, in.ID, l.ID)
}
