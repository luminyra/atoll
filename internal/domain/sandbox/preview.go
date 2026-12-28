package sandbox

import (
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultPreview is the default lifetime of a preview link.
	DefaultPreview = time.Hour
	// MaxPreviews bounds the open preview links of one sandbox.
	MaxPreviews = 20
	// PreviewPath is reserved for atoll's own preview endpoints.
	PreviewPath = "/.atoll/"
	// OpenPath turns a preview token query parameter into a host cookie.
	OpenPath = PreviewPath + "open"
)

// Preview is a link to a program that listens in a sandbox, for a browser.
type Preview struct {
	ID      string    `json:"id"`
	Port    int       `json:"port"`
	URL     string    `json:"url,omitempty" db:"-"`
	Created time.Time `json:"created_at" db:"created_at"`
	Expires time.Time `json:"expires_at" db:"expires_at"`
}

// PreviewSite is where previews are served: each at a name of its own beneath
// Host.
type PreviewSite struct {
	Scheme, Host string
}

// Origin returns the full origin for preview id.
func (p PreviewSite) Origin(id string) string { return p.Scheme + "://" + id + "." + p.Host }

// CookieName returns the cookie name holding the preview secret.
func (p PreviewSite) CookieName() string {
	if p.Scheme == "https" {
		return "__Host-atoll-preview"
	}
	return "atoll-preview"
}

// ParsePreviewURL validates and parses a wildcard preview URL.
func ParsePreviewURL(s string) (PreviewSite, error) {
	u, err := url.Parse(s)
	if err != nil || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return PreviewSite{}, Refuse(ErrInvalid, "the preview URL must be like https://*.preview.example.com")
	}
	host, ok := strings.CutPrefix(strings.ToLower(u.Host), "*.")
	name := strings.TrimPrefix(strings.ToLower(u.Hostname()), "*.")
	if _, err := netip.ParseAddr(name); !ok || err == nil || name == "" || strings.ContainsAny(name, "*:") {
		return PreviewSite{}, Refuse(ErrInvalid, "the preview URL must be like https://*.preview.example.com")
	}
	local := name == "localhost" || strings.HasSuffix(name, ".localhost")
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return PreviewSite{}, Refuse(ErrInvalid, "the preview URL must be https, or http beneath localhost: links and pages would cross the network in the clear")
	}
	host = strings.TrimSuffix(host, map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
	return PreviewSite{Scheme: u.Scheme, Host: host}, nil
}

// CheckPreviewURL returns an error matching ErrInvalid unless u can be a PreviewURL.
func CheckPreviewURL(u string) error {
	_, err := ParsePreviewURL(u)
	return err
}

// Visited is a preview that a visitor may see, together with its lease.
type Visited struct {
	Port    int
	Expires time.Time
	Lease   LeaseRecord
}
