package atoll

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/isle"
)

func TestPreviewURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://*.preview.example.com": "https://x.preview.example.com", "https://*.Preview.Example:443/": "https://x.preview.example",
		"https://*.preview.example:8443": "https://x.preview.example:8443", "http://*.localhost:9150": "http://x.localhost:9150", "http://*.preview.localhost": "http://x.preview.localhost",
		"http://*.preview.example": "", "https://preview.example": "", "https://*.*.example": "", "https://*.10.0.0.1": "", "https://*.preview.example/x": "",
		"https://u@*.preview.example": "", "ftp://*.preview.example": "", "*.preview.example": "", "": "", "https://*.": "", "http://*.localhost.example": "",
	} {
		site, err := parsePreviewURL(in)
		if want == "" && !errors.Is(err, isle.ErrInvalid) || want != "" && (err != nil || site.origin("x") != want) {
			t.Errorf("%q: %+v, %v", in, site, err)
		}
	}
	if _, err := newService(nil, Config{PreviewURL: "x"}); err == nil {
		t.Error("no database")
	}
}

// Browsers send a preview's cookie along when a page of another preview, on
// the same domain, asks for something.
func TestForeign(t *testing.T) {
	const origin = "https://a.preview.example"
	for name, tc := range map[string]struct {
		method, site, mode, from, upgrade string
		want                              bool
	}{
		"typed":                      {"GET", "none", "navigate", "", "", false},
		"its own script":             {"POST", "same-origin", "cors", origin, "", false},
		"its own WebSocket":          {"GET", "same-origin", "websocket", origin, "websocket", false},
		"a link elsewhere":           {"GET", "cross-site", "navigate", "", "", false},
		"a neighbor's script":        {"GET", "same-site", "cors", "https://b.preview.example", "", true},
		"a neighbor's image":         {"GET", "same-site", "no-cors", "", "", true},
		"a neighbor's form":          {"POST", "same-site", "navigate", "https://b.preview.example", "", true},
		"a neighbor's WebSocket":     {"GET", "same-site", "websocket", "https://b.preview.example", "websocket", true},
		"an old browser's WebSocket": {"GET", "", "", "https://b.preview.example", "websocket", true},
		"an old browser's own":       {"GET", "", "", origin, "websocket", false},
		"no browser":                 {"POST", "", "", "", "", false},
	} {
		r := httptest.NewRequest(tc.method, "/", nil)
		for k, v := range map[string]string{"Sec-Fetch-Site": tc.site, "Sec-Fetch-Mode": tc.mode, "Origin": tc.from, "Upgrade": tc.upgrade} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if got := foreign(r, origin); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestDots(t *testing.T) {
	for p, want := range map[string]bool{"/": false, "/a/..b/.c": false, "/..": true, "/a/../b": true, "/a/.": true, `/a\..\b`: true, "/...": false} {
		if dots(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

// What goes to the sandbox, and what comes back.
func TestPreviewRewrites(t *testing.T) {
	site := previewSite{"https", "preview.example"}
	origin := site.origin("a")
	in := httptest.NewRequest("POST", origin+"/x%2Fy/z?q=%20", nil)
	in.Header.Set("Origin", origin)
	in.Header.Set("Referer", origin+"/page")
	in.Header.Add("Cookie", "one=1; __Host-atoll-preview=secret;two=2")
	in.Header.Add("Cookie", "__Host-atoll-preview=secret")
	in.Header.Set("X-Real-Ip", "192.0.2.1")
	r := &httputil.ProxyRequest{In: in, Out: in.Clone(t.Context())}
	target, _ := url.Parse("http://127.0.0.1:40001/proxy/3000")
	in.Header.Set("X-Agent-Token", "forged")
	site.rewrite(r, isle.Route{URL: target, Header: http.Header{"X-Agent-Token": {"real"}}}, origin, 3000)
	h := r.Out.Header
	if got := r.Out.URL.String(); got != "http://127.0.0.1:40001/proxy/3000/x%2Fy/z?q=%20" || r.Out.Host != "localhost:3000" {
		t.Error(got, r.Out.Host)
	}
	if h.Get("Origin") != "http://localhost:3000" || h.Get("Referer") != "http://localhost:3000/page" || strings.Join(h.Values("Cookie"), "|") != "one=1; two=2" || h.Get("X-Real-Ip") != "" || strings.Join(h.Values("X-Agent-Token"), "|") != "real" {
		t.Errorf("%v", h)
	}

	for location, want := range map[string]string{
		"http://localhost:3000/login?x=1": "/login?x=1", "http://127.0.0.1:3000": "/", "/next": "/next", "https://example.com/a": "https://example.com/a",
		"http://localhost:3000//evil.example/a": "/evil.example/a", "http://localhost:4000/": "http://localhost:4000/", "": "",
	} {
		res := &http.Response{StatusCode: 302, Header: http.Header{}}
		if location != "" {
			res.Header.Set("Location", location)
		}
		res.Header.Add("Set-Cookie", "s=1; Path=/; Domain=preview.example; HttpOnly")
		res.Header.Add("Set-Cookie", "__Host-atoll-preview=mine; Path=/")
		res.Header.Set("Cache-Control", "public, max-age=600")
		site.answer(res, 3000)
		if got := res.Header.Get("Location"); got != want {
			t.Errorf("%s: %s, want %s", location, got, want)
		}
		if c := res.Header.Values("Set-Cookie"); len(c) != 1 || c[0] != "s=1; Path=/; HttpOnly" || res.Header.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("%q %v", c, res.Header)
		}
	}
}

// Without a database, whatever is not a preview's own host answers nothing.
func TestPreviewHosts(t *testing.T) {
	s := &Service{}
	get := func(target string) int {
		w := httptest.NewRecorder()
		s.PreviewHandler().ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		return w.Code
	}
	if got := get("https://" + someLease + ".preview.example/"); got != 404 {
		t.Errorf("without previews: %d", got)
	}
	s = &Service{site: &sandbox.PreviewSite{Scheme: "https", Host: "preview.example"}}
	for target, want := range map[string]int{
		"https://preview.example/": 404, "https://x.preview.example/": 404, "https://" + someLease + ".other.example/": 404, "https://a." + someLease + ".preview.example/": 404,
		"https://" + someLease + ".preview.example/": 401, "https://" + someLease + ".preview.example/.atoll/open": 401, "https://" + someLease + ".preview.example/.atoll/x": 404,
		"https://" + someLease + ".preview.example/a/%2e%2e/b": 400,
	} {
		if got := get(target); got != want {
			t.Errorf("%s: %d, want %d", target, got, want)
		}
	}
}
