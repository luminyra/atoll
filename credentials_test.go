package atoll

import (
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/isle"
)

func TestCredentialValues(t *testing.T) {
	s := &Service{c: Config{Credentials: map[string]string{"a": "user:pass", "b": "two\nlines"}}}
	for scheme, want := range map[string]string{"basic": "Basic dXNlcjpwYXNz", "bearer": "Bearer user:pass", "": "user:pass"} {
		got, err := s.credentials([]Credential{{Name: "a", Host: "git.example.com", Methods: []string{"GET"}, Paths: []string{"/*"}, Scheme: scheme}})
		if err != nil || got[0].Value != want || got[0].Header != "Authorization" {
			t.Errorf("%s: %+v, %v", scheme, got, err)
		}
	}
	for _, name := range []string{"b", "c"} {
		if _, err := s.credentials([]Credential{{Name: name, Host: "git.example.com", Methods: []string{"GET"}, Paths: []string{"/*"}}}); !errors.Is(err, isle.ErrInvalid) || strings.Contains(err.Error(), "lines") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCredentialsOfATemplate(t *testing.T) {
	good := Credential{Name: "git", Host: "git.example.com", Methods: []string{"GET"}, Paths: []string{"/a/*"}, Scheme: "basic"}
	for name, tc := range map[string]struct {
		change func(*Definition)
		want   string // in the error, or none
	}{
		"good":           {func(*Definition) {}, ""},
		"by a wildcard":  {func(d *Definition) { d.Domains = []string{"*.example.com"} }, ""},
		"public":         {func(d *Definition) { d.Public, d.Domains = true, nil }, "need domains"},
		"a closed host":  {func(d *Definition) { d.Domains = []string{"example.com"} }, "does not open"},
		"the same twice": {func(d *Definition) { d.Credentials = append(d.Credentials, good) }, "same name"},
		"the same places": {func(d *Definition) {
			c := good
			c.Name, c.Paths = "b", []string{"/*"}
			d.Credentials = append(d.Credentials, c)
		}, "same requests"},
		"no paths": {func(d *Definition) { d.Credentials[0].Paths = nil }, "paths"},
		"a scheme": {func(d *Definition) { d.Credentials[0].Scheme = "digest" }, "scheme"},
	} {
		d := Definition{Domains: []string{"git.example.com"}, Credentials: []Credential{good}}
		tc.change(&d)
		if err := d.validCredentials(); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Verify finds a backend that sends a credential to another host.
func TestVerifyCredentials(t *testing.T) {
	const page, refusal = "HTTP/1.1 200 OK\r\n\r\n", "HTTP/1.1 403 Forbidden\r\n\r\nrequest authority does not match the intercepted destination"
	for name, tc := range map[string]struct {
		own, other, inside string
		failed             int
	}{
		"safe":                  {page, refusal, "401", 0},
		"sent to another host":  {page, "HTTP/1.1 403 Forbidden\r\n\r\nthe site's own", "401", 1},
		"no answer":             {"", "", "401", 2},
		"the value is in there": {page, refusal, "401 atoll-probe-value", 1},
		"the sidecar tells it":  {page, refusal, "{}", 1},
	} {
		p := newFake()
		p.shell = func(_, line string) string {
			switch {
			case strings.Contains(line, "Host: atoll.invalid"):
				return tc.other
			case strings.Contains(line, "Host: "+probeDomain):
				return tc.own
			}
			return tc.inside
		}
		s, failed := &Service{c: Config{Provider: p}, denied: isle.Internal()}, 0
		if err := s.probeCredentials(t.Context(), func(_, _ string, passed bool, _ string) {
			if !passed {
				failed++
			}
		}); err != nil || failed != tc.failed || len(p.sandboxes) != 0 {
			t.Errorf("%s: %d failed, %v", name, failed, err)
		}
	}
}
