package atoll

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/luminyra/isle"
)

// Credential says which HTTPS requests of a template's sandboxes get a
// header, whose value is Config.Credentials' of that name. It is added outside
// the sandbox: nothing in there reads it, but whatever runs there can use it.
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

func (c Credential) with(value string) isle.Credential {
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
	return isle.Credential{Name: c.Name, Host: c.Host, Methods: c.Methods, Paths: c.Paths, Header: header, Value: value}
}

// maxCredentials bounds those of a template.
const maxCredentials = 20

func (d Definition) validCredentials() error {
	bad := func(text string) error { return refuse(isle.ErrInvalid, text) }
	if len(d.Credentials) > 0 && d.Public {
		return bad("credentials need domains: a public sandbox could send them on to anybody")
	}
	if len(d.Credentials) > maxCredentials {
		return bad(fmt.Sprintf("a template has at most %d credentials", maxCredentials))
	}
	for i, c := range d.Credentials {
		if c.Scheme != "" && c.Scheme != "basic" && c.Scheme != "bearer" {
			return bad("the scheme of credential " + c.Name + " must be basic, bearer or empty")
		}
		x := c.with("x")
		if err := x.Validate(); err != nil {
			return bad(strings.TrimPrefix(err.Error(), isle.ErrInvalid.Error()+": ") + " (" + c.Name + ")")
		}
		if !slices.ContainsFunc(d.Domains, func(name string) bool {
			above, any := strings.CutPrefix(name, "*")
			return name == c.Host || any && strings.HasSuffix(c.Host, above)
		}) {
			return bad("credential " + c.Name + " is for " + c.Host + ", which domains does not open")
		}
		for _, o := range d.Credentials[:i] {
			if o.Name == c.Name || x.Overlap(o.with("x")) {
				return bad("credentials " + o.Name + " and " + c.Name + " have the same name, or are for the same requests")
			}
		}
	}
	return nil
}

// credentials returns those of a template with their values. The error names
// what atoll's configuration lacks.
func (s *Service) credentials(list []Credential) ([]isle.Credential, error) {
	var out []isle.Credential
	for _, c := range list {
		value, ok := s.c.Credentials[c.Name]
		if !ok {
			return nil, refuse(isle.ErrInvalid, "atoll's configuration has no credential "+c.Name)
		}
		x := c.with(value)
		if err := x.Validate(); err != nil {
			return nil, refuse(isle.ErrInvalid, "the value of credential "+c.Name+" cannot be a header")
		}
		out = append(out, x)
	}
	return out, nil
}
