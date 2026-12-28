package sandbox

import (
	"encoding/base64"
	"fmt"
	"net/netip"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// MaxWarm bounds Definition.Warm.
	MaxWarm = 100
	// MaxCredentials bounds the credentials of a template.
	MaxCredentials = 20
)

// Credential says which HTTPS requests of a template's sandboxes get a
// header, whose value is Config.Credentials' of that name.
type Credential struct {
	Name string `toml:"name" json:"name"`
	// Host is one of the template's domains, or beneath a wildcard of them.
	Host string `toml:"host" json:"host"`
	// Methods and Paths limit the requests. A path that ends in * covers all
	// that start with what precedes. "/*" is the whole host.
	Methods []string `toml:"methods" json:"methods"`
	Paths   []string `toml:"paths" json:"paths"`
	// Header is Authorization unless it is named.
	Header string `toml:"header" json:"header"`
	// Scheme is basic for a value user:password, bearer for a token, or empty
	// for a value that is the whole header.
	Scheme string `toml:"scheme" json:"scheme"`
}

// ResolvedCredential is a Credential combined with its secret header value.
type ResolvedCredential struct {
	Name    string
	Host    string
	Methods []string
	Paths   []string
	Header  string
	Value   string
}

var (
	validIDRe   = regexp.MustCompile("^[a-zA-Z0-9_-]{1,80}$")
	domainRe    = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	envNameRe   = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,127}$")
	headerTokRe = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
	upperRe     = regexp.MustCompile("^[A-Z]{1,32}$")
)

var fixedHeaders = []string{
	"host", "content-length", "content-type", "transfer-encoding", "connection", "upgrade", "te", "trailer",
	"proxy-authorization", "proxy-authenticate", "forwarded", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto",
}

// ValidID reports whether id is 1 to 80 ASCII letters, digits, underscores or hyphens.
func ValidID(id string) bool { return validIDRe.MatchString(id) }

// ValidDomain reports whether s is a lower-case domain name or wildcard.
func ValidDomain(s string) bool { return len(s) <= 253 && domainRe.MatchString(s) }

// ValidEnv reports whether name and value can be an environment variable.
func ValidEnv(name, value string) bool {
	return envNameRe.MatchString(name) && !strings.ContainsRune(value, 0)
}

// ValidPath reports whether p is an absolute, clean path of at most 4096 bytes
// without control characters.
func ValidPath(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 4096 && path.Clean(p) == p &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// With builds a ResolvedCredential using value and c's scheme/header defaults.
func (c Credential) With(value string) ResolvedCredential {
	switch c.Scheme {
	case "basic":
		value = "Basic " + base64.StdEncoding.EncodeToString([]byte(value))
	case "bearer":
		value = "Bearer " + value
	}
	header := c.Header
	if header == "" {
		header = "Authorization"
	}
	return ResolvedCredential{Name: c.Name, Host: c.Host, Methods: c.Methods, Paths: c.Paths, Header: header, Value: value}
}

// Validate checks a resolved credential without revealing its value.
func (c ResolvedCredential) Validate() error {
	switch {
	case !ValidID(c.Name):
		return Refuse(ErrInvalid, "a credential's name")
	case !ValidDomain(c.Host) || strings.HasPrefix(c.Host, "*"):
		return Refuse(ErrInvalid, "a credential is for one host, by its name")
	case len(c.Methods) == 0 || slices.ContainsFunc(c.Methods, func(m string) bool { return !upperRe.MatchString(m) }):
		return Refuse(ErrInvalid, "a credential's methods, such as GET")
	case len(c.Paths) == 0 || slices.ContainsFunc(c.Paths, func(p string) bool { return !validPattern(p) }):
		return Refuse(ErrInvalid, "a credential's paths start with / and have * at the end only")
	case !headerTokRe.MatchString(c.Header) || slices.Contains(fixedHeaders, strings.ToLower(c.Header)):
		return Refuse(ErrInvalid, "a credential's header")
	case c.Value == "" || len(c.Value) > 16<<10 || strings.TrimSpace(c.Value) != c.Value ||
		strings.ContainsFunc(c.Value, func(r rune) bool { return r < ' ' || r > '~' }):
		return Refuse(ErrInvalid, "a credential's value must be printable ASCII without spaces around it")
	}
	return nil
}

func validPattern(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= 1024 && !strings.Contains(p[:len(p)-1], "*") &&
		!strings.Contains(p, "/../") && !strings.HasSuffix(p, "/..") &&
		!strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r > '~' || r == '?' || r == '#' || r == '%' || r == '\\' })
}

// Overlap reports whether one request could receive the header from both c and d.
func (c ResolvedCredential) Overlap(d ResolvedCredential) bool {
	return strings.EqualFold(c.Host, d.Host) && strings.EqualFold(c.Header, d.Header) &&
		slices.ContainsFunc(c.Methods, func(m string) bool { return slices.Contains(d.Methods, m) }) &&
		slices.ContainsFunc(c.Paths, func(p string) bool {
			return slices.ContainsFunc(d.Paths, func(q string) bool { return covers(p, q) || covers(q, p) })
		})
}

func covers(p, q string) bool {
	start, any := strings.CutSuffix(p, "*")
	return p == q || any && strings.HasPrefix(q, start)
}

// ResolveCredentials binds template credentials to configured secret values.
func ResolveCredentials(list []Credential, values map[string]string) ([]ResolvedCredential, error) {
	var out []ResolvedCredential
	for _, c := range list {
		value, ok := values[c.Name]
		if !ok {
			return nil, Refuse(ErrInvalid, "atoll's configuration has no credential "+c.Name)
		}
		x := c.With(value)
		if err := x.Validate(); err != nil {
			return nil, Refuse(ErrInvalid, "the value of credential "+c.Name+" cannot be a header")
		}
		out = append(out, x)
	}
	return out, nil
}

// Definition is a version of a template to publish, and who may use the
// template.
type Definition struct {
	Name        string        `toml:"name"`
	Image       string        `toml:"image"`
	CPU         int           `toml:"cpu"`
	MemoryMiB   int           `toml:"memory_mib"`
	DiskMiB     int           `toml:"disk_mib"`
	DefaultTTL  time.Duration `toml:"default_ttl"`
	MaxTTL      time.Duration `toml:"max_ttl"`
	Public      bool          `toml:"public"`
	Domains     []string      `toml:"domains"`
	Previews    bool          `toml:"previews"`
	Credentials []Credential  `toml:"credentials"`
	Warm        int           `toml:"warm"`
	Allow       []string      `toml:"allow"`
}

var (
	templateNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`)
	pinnedImageRe  = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	accessIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// ValidTemplateName reports whether name is a user-facing Atoll template identifier.
func ValidTemplateName(name string) bool { return templateNameRe.MatchString(name) }

// Validate checks every invariant of a template Definition.
func (d Definition) Validate() error {
	bad := func(text string) error { return Refuse(ErrInvalid, text) }
	switch {
	case !ValidTemplateName(d.Name):
		return bad("name must be 1 to 64 lower-case letters, digits, dots, dashes and underscores")
	case !pinnedImageRe.MatchString(d.Image):
		return bad("image must name its digest: name@sha256:…")
	case d.CPU < 1, d.MemoryMiB < 128:
		return bad("cpu must be at least 1 and memory_mib at least 128")
	case d.DiskMiB < 0:
		return bad("disk_mib must not be negative")
	case d.Warm < 0, d.Warm > MaxWarm:
		return bad(fmt.Sprintf("warm must be 0 to %d", MaxWarm))
	case d.DefaultTTL < time.Second, d.MaxTTL < d.DefaultTTL, d.MaxTTL > 24*time.Hour:
		return bad("default_ttl must be at least 1s, and max_ttl between default_ttl and 24h")
	case d.Public && len(d.Domains) > 0:
		return bad("public and domains exclude each other")
	}
	for _, name := range d.Domains {
		if !ValidDomain(name) {
			return bad("domains takes lower-case names, with *. in front for those beneath, not " + name)
		}
	}
	if err := d.ValidCredentials(); err != nil {
		return err
	}
	for _, a := range d.Allow {
		app, org, both := strings.Cut(a, "/")
		if !accessIDRe.MatchString(app) || both && !accessIDRe.MatchString(org) {
			return bad("allow takes APP or APP/ORGANIZATION, not " + a)
		}
	}
	return nil
}

// ValidCredentials checks that all credentials of d are well-formed, allowed
// by Domains, and non-overlapping.
func (d Definition) ValidCredentials() error {
	bad := func(text string) error { return Refuse(ErrInvalid, text) }
	if len(d.Credentials) > 0 && d.Public {
		return bad("credentials need domains: a public sandbox could send them on to anybody")
	}
	if len(d.Credentials) > MaxCredentials {
		return bad(fmt.Sprintf("a template has at most %d credentials", MaxCredentials))
	}
	for i, c := range d.Credentials {
		if c.Scheme != "" && c.Scheme != "basic" && c.Scheme != "bearer" {
			return bad("the scheme of credential " + c.Name + " must be basic, bearer or empty")
		}
		x := c.With("x")
		if err := x.Validate(); err != nil {
			text, _ := RefusalText(err)
			return bad(text + " (" + c.Name + ")")
		}
		if !slices.ContainsFunc(d.Domains, func(name string) bool {
			above, any := strings.CutPrefix(name, "*")
			return name == c.Host || any && strings.HasSuffix(c.Host, above)
		}) {
			return bad("credential " + c.Name + " is for " + c.Host + ", which domains does not open")
		}
		for _, o := range d.Credentials[:i] {
			if o.Name == c.Name || x.Overlap(o.With("x")) {
				return bad("credentials " + o.Name + " and " + c.Name + " have the same name, or are for the same requests")
			}
		}
	}
	return nil
}

// NormalizedDomains returns the sorted, deduplicated domain list of d.
func (d Definition) NormalizedDomains() []string {
	list := slices.Clone(d.Domains)
	slices.Sort(list)
	return append([]string{}, slices.Compact(list)...)
}

// Version is a persisted template version.
type Version struct {
	Template    string
	Version     int
	Image       string
	CPU         int
	MemoryMiB   int
	DiskMiB     int
	DefaultTTL  int64
	MaxTTL      int64
	Public      bool
	Domains     []string
	Previews    bool
	Credentials []Credential
	Warm        int
	CreatedBy   string
	CreatedAt   time.Time
	RevokedAt   *time.Time
}

// Same reports whether v matches Definition d.
func (v Version) Same(d Definition) bool {
	return v.Image == d.Image && v.CPU == d.CPU && v.MemoryMiB == d.MemoryMiB && v.DiskMiB == d.DiskMiB &&
		v.Public == d.Public && v.Previews == d.Previews && v.Warm == d.Warm &&
		v.DefaultTTL == int64(d.DefaultTTL/time.Second) && v.MaxTTL == int64(d.MaxTTL/time.Second) &&
		slices.Equal(v.Domains, d.NormalizedDomains()) &&
		slices.EqualFunc(v.Credentials, d.Credentials, func(a, b Credential) bool { return reflect.DeepEqual(a, b) })
}

// ToOffer converts a Version into a caller-facing Offer.
func (v Version) ToOffer() Offer {
	return Offer{
		Name: v.Template, Version: v.Version, CPU: v.CPU, MemoryMiB: v.MemoryMiB, DiskMiB: v.DiskMiB,
		DefaultTTLSeconds: v.DefaultTTL, MaxTTLSeconds: v.MaxTTL, Public: v.Public, Domains: v.Domains,
		Previews: v.Previews, Credentials: append([]Credential{}, v.Credentials...),
	}
}

// Egress builds the network policy for sandboxes of this version.
func (v Version) Egress(denied []netip.Prefix) Egress {
	return Egress{Public: v.Public, Allow: v.Domains, Deny: denied}
}

// Offer is a template that a caller may use, in its current version.
type Offer struct {
	Name              string       `json:"name"`
	Version           int          `json:"version"`
	CPU               int          `json:"cpu"`
	MemoryMiB         int          `json:"memory_mib"`
	DiskMiB           int          `json:"disk_mib,omitempty"`
	DefaultTTLSeconds int64        `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64        `json:"max_ttl_seconds"`
	Public            bool         `json:"public"`
	Domains           []string     `json:"domains"`
	Previews          bool         `json:"previews"`
	Credentials       []Credential `json:"credentials"`
}

// Template is a template as operators see it.
type Template struct {
	Name     string            `json:"name"`
	Current  *int              `json:"current"`
	Disabled bool              `json:"disabled"`
	Allow    []string          `json:"allow"`
	Versions []TemplateVersion `json:"versions"`
}

// TemplateVersion is one version of a Template.
type TemplateVersion struct {
	Version           int          `json:"version"`
	Image             string       `json:"image"`
	CPU               int          `json:"cpu"`
	MemoryMiB         int          `json:"memory_mib"`
	DiskMiB           int          `json:"disk_mib"`
	DefaultTTLSeconds int64        `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64        `json:"max_ttl_seconds"`
	Public            bool         `json:"public"`
	Domains           []string     `json:"domains"`
	Previews          bool         `json:"previews"`
	Credentials       []Credential `json:"credentials"`
	Warm              int          `json:"warm"`
	CreatedBy         string       `json:"created_by"`
	CreatedAt         time.Time    `json:"created_at"`
	RevokedAt         *time.Time   `json:"revoked_at,omitempty"`
	Leases            int          `json:"active_leases"`
}
