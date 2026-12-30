package atoll

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Preview is a link to a program that listens in a sandbox, for a browser.
type Preview struct {
	ID   string `json:"id"`
	Port int    `json:"port"`
	// Mode describes the preview edge, as in PreviewList.
	Mode string `json:"mode"`
	// URL opens the preview for whoever has it, until it expires: give it to
	// those who may see it only. Previews does not return it.
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Preview returns a link to a TCP port of the sandbox, on which a program
// serves HTTP on 127.0.0.1 or every address, now or later. It opens for ttl, up
// to a day, or an hour when zero, and no longer than the sandbox lives.
//
// The template must allow previews, else it is ErrDenied, and atoll must serve
// them, else it is ErrInvalid. It is not repeated when atoll does not answer:
// a link that nobody knows would stay open.
func (s *Sandbox) Preview(ctx context.Context, port int, ttl time.Duration) (Preview, error) {
	var out Preview
	in := struct {
		Port       int   `json:"port"`
		TTLSeconds int64 `json:"ttl_seconds,omitzero"`
	}{port, seconds(ttl)}
	c := *s.c
	c.retry = -1
	err := c.call(ctx, http.MethodPost, s.path("/previews"), "", in, &out, 0)
	return out, err
}

// Previews returns the sandbox's open previews, without their URLs.
func (s *Sandbox) Previews(ctx context.Context) ([]Preview, error) {
	out, err := s.ListPreviews(ctx)
	return out.Previews, err
}

// PreviewList includes the edge mode even when there are no open previews.
type PreviewList struct {
	// Mode is integrated, standalone or disabled. Older servers omit it.
	Mode     string    `json:"mode"`
	Previews []Preview `json:"previews"`
}

// ListPreviews returns the edge mode and open previews without their URLs.
func (s *Sandbox) ListPreviews(ctx context.Context) (PreviewList, error) {
	var out PreviewList
	err := s.c.call(ctx, http.MethodGet, s.path("/previews"), "", nil, &out, 0)
	for i := range out.Previews {
		out.Previews[i].Mode = out.Mode
	}
	return out, err
}

// ClosePreview ends a preview, given by its ID. Connections through it end
// within half a minute.
func (s *Sandbox) ClosePreview(ctx context.Context, id string) error {
	return s.c.call(ctx, http.MethodDelete, s.path("/previews/"+url.PathEscape(id)), "", nil, nil, 0)
}
