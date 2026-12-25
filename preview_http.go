package atoll

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/isle"
)

const (
	// openPath is where a link leads: it takes the token out of the URL and
	// into a cookie. Nothing beneath previewPath reaches the sandbox.
	previewPath = "/.atoll/"
	openPath    = previewPath + "open"
	// maxVisits bounds the requests to previews that are open at once, so that
	// they leave the tenant API its files and memory. More wait.
	maxVisits = 512
)

// recheck is how often a connection through a preview that stays open is
// checked again. Tests shorten it.
var recheck = 30 * time.Second

// PreviewHandler serves the previews, each at a host of its own beneath
// Config.PreviewURL. Give it a listener apart from the tenant API's. What it
// serves are pages of the sandboxes: whatever they do, they do in the browser
// of whoever opened the link.
//
// Requests are not logged or traced: a link holds a secret.
func (s *Service) PreviewHandler() http.Handler {
	transport := &http.Transport{
		// Not the proxy of the environment: sandboxes are on this machine.
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		// Answers pass as they are.
		DisableCompression:  true,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
	slots := make(chan struct{}, maxVisits)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.site == nil {
			http.NotFound(w, r)
			return
		}
		id, ok := strings.CutSuffix(strings.ToLower(r.Host), "."+s.site.host)
		if u, err := uuid.Parse(id); !ok || err != nil || u.String() != id {
			http.NotFound(w, r)
			return
		}
		origin := s.site.origin(id)
		if strings.HasPrefix(r.URL.Path, previewPath) {
			s.openVisit(w, r, id)
			return
		}
		if foreign(r, origin) {
			say(w, http.StatusForbidden, "Another site may not send this request to a preview.")
			return
		}
		if dots(r.URL.Path) {
			say(w, http.StatusBadRequest, "The path must not have . or .. in it.")
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-r.Context().Done():
			return
		}
		v, ok := s.admitVisit(w, r, id, s.site.secret(r))
		if !ok {
			return
		}
		target, err := s.ports.Port(r.Context(), v.Lease.ExternalID, v.Port)
		if err != nil {
			slog.WarnContext(r.Context(), "atoll cannot reach a port of a sandbox", slog.String("lease", v.Lease.ID), slog.Any("error", err))
			say(w, http.StatusBadGateway, "The sandbox cannot be reached right now.")
			return
		}
		ctx, stop := context.WithDeadline(r.Context(), v.Expires)
		defer stop()
		go s.watchVisit(ctx, stop, recheck, id, s.site.secret(r))
		(&httputil.ReverseProxy{
			Transport:     transport,
			FlushInterval: -1,
			Rewrite:       func(p *httputil.ProxyRequest) { s.site.rewrite(p, target, origin, v.Port) },
			ModifyResponse: func(res *http.Response) error {
				s.site.answer(res, v.Port)
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if r.Context().Err() == nil {
					slog.WarnContext(r.Context(), "a preview failed", slog.String("lease", v.Lease.ID), slog.Any("error", err))
				}
				say(w, http.StatusBadGateway, "The sandbox did not answer.")
			},
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		}).ServeHTTP(w, r.WithContext(ctx))
	})
}

// say answers with atoll's own words.
func say(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

// openVisit turns the token of a link into a cookie, which the browser sends to
// this preview alone, and leads to the page.
func (s *Service) openVisit(w http.ResponseWriter, r *http.Request, id string) {
	if r.URL.Path != openPath || r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	secret := r.URL.Query().Get("token")
	v, ok := s.admitVisit(w, r, id, secret)
	if !ok {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.site.cookie(), Value: secret, Path: "/", Expires: v.Expires,
		HttpOnly: true, Secure: s.site.scheme == "https", SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// admitVisit returns the preview that secret opens when its sandbox can be
// used, waiting a moment for one that is held, and answers the request if not.
func (s *Service) admitVisit(w http.ResponseWriter, r *http.Request, id, secret string) (v visited, ok bool) {
	err := ErrUnauthenticated
	if secret != "" {
		err = poll(r.Context(), heldFor, func() (bool, error) {
			var err error
			v, err = s.cmd().visit.Handle(r.Context(), visitPreview{ID: id, Secret: secret})
			return !v.Lease.held(), err
		})
	}
	switch {
	case errors.Is(err, ErrUnauthenticated):
		say(w, http.StatusUnauthorized, "This preview is not open to you, or not any more. Ask for a new link.")
	case err != nil:
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "atoll cannot look up a preview", slog.Any("error", err))
		}
		say(w, http.StatusServiceUnavailable, "Previews are not available right now.")
	case v.Lease.held():
		say(w, http.StatusServiceUnavailable, "The sandbox is being checked. Try again in a moment.")
	case !v.Lease.usable():
		say(w, http.StatusGone, "The sandbox of this preview has ended.")
	default:
		return v, true
	}
	return v, false
}

// watchVisit ends a request, such as a WebSocket, whose preview was closed or
// whose sandbox is stopped.
func (s *Service) watchVisit(ctx context.Context, stop context.CancelFunc, every time.Duration, id, secret string) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		v, err := s.cmd().visit.Handle(ctx, visitPreview{ID: id, Secret: secret})
		if errors.Is(err, ErrUnauthenticated) || err == nil && !v.Lease.usable() && !v.Lease.held() {
			stop()
			return
		}
	}
}

// cookie is the name of the cookie with the preview's secret. With the prefix,
// browsers take it from this very host only, so that a page of another preview
// cannot replace it.
func (p previewSite) cookie() string {
	if p.scheme == "https" {
		return "__Host-atoll-preview"
	}
	return "atoll-preview"
}

func (p previewSite) secret(r *http.Request) string {
	c, err := r.Cookie(p.cookie())
	if err != nil {
		return ""
	}
	return c.Value
}

// foreign reports whether a page elsewhere sent the request. Previews are sites
// of one domain, so the browser sends their cookies along when a page of one
// sandbox asks for another's. Following a link, or a frame, is fine.
func foreign(r *http.Request, origin string) bool {
	upgrade := r.Header.Get("Upgrade") != ""
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "same-site", "cross-site":
		return r.Method != http.MethodGet || upgrade || r.Header.Get("Sec-Fetch-Mode") != "navigate"
	}
	from := r.Header.Get("Origin")
	return from != "" && from != origin
}

// dots reports whether a path has a segment that leads elsewhere.
func dots(p string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), func(s string) bool { return s == "." || s == ".." })
}

// rewrite sends a request on to the sandbox as one for localhost: development
// servers refuse hosts that they do not know.
func (p previewSite) rewrite(r *httputil.ProxyRequest, to isle.Route, origin string, port int) {
	target := to.URL
	out, local := r.Out, "localhost:"+strconv.Itoa(port)
	out.URL.Scheme, out.URL.Host = target.Scheme, target.Host
	out.URL.Path, out.URL.RawPath = target.Path+r.In.URL.Path, target.Path+r.In.URL.EscapedPath()
	out.URL.RawQuery = r.In.URL.RawQuery
	out.Host = local
	out.Header.Del("X-Real-Ip")
	if out.Header.Get("Origin") == origin {
		out.Header.Set("Origin", "http://"+local)
	}
	if rest, ok := strings.CutPrefix(out.Header.Get("Referer"), origin+"/"); ok {
		out.Header.Set("Referer", "http://"+local+"/"+rest)
	}
	// The sandbox has no business with the visitor's secret.
	var kept []string
	for _, line := range out.Header.Values("Cookie") {
		for c := range strings.SplitSeq(line, ";") {
			c = strings.TrimSpace(c)
			if name, _, _ := strings.Cut(c, "="); c != "" && strings.TrimSpace(name) != p.cookie() {
				kept = append(kept, c)
			}
		}
	}
	out.Header.Del("Cookie")
	if len(kept) > 0 {
		out.Header.Set("Cookie", strings.Join(kept, "; "))
	}
	// What the provider asks for, whatever the visitor sent by these names.
	maps.Copy(out.Header, to.Header)
}

// nobody is the agent's answer when nothing listens on a port.
const nobody = "Bad Gateway\n"

// answer changes what a program that takes itself for localhost says so that it
// is right for the browser, and for this host alone.
func (p previewSite) answer(res *http.Response, port int) {
	h, local := res.Header, "localhost:"+strconv.Itoa(port)
	if u, err := url.Parse(h.Get("Location")); err == nil && (u.Host == local || u.Host == "127.0.0.1:"+strconv.Itoa(port)) {
		u.Scheme, u.Host = "", ""
		if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
			u.Path, u.RawPath = "/"+strings.TrimLeft(u.Path, "/"), ""
		}
		h.Set("Location", u.String())
	}
	cookies := h.Values("Set-Cookie")
	h.Del("Set-Cookie")
	for _, c := range cookies {
		// Without a domain, a cookie does not reach the other previews.
		parts := slices.DeleteFunc(strings.Split(c, ";"), func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return strings.EqualFold(strings.TrimSpace(name), "domain")
		})
		if name, _, _ := strings.Cut(c, "="); strings.TrimSpace(name) != p.cookie() && len(parts) > 0 {
			h.Add("Set-Cookie", strings.Join(parts, ";"))
		}
	}
	// A cache between here and the browser does not ask for the cookie.
	if !strings.Contains(strings.ToLower(h.Get("Cache-Control")), "no-store") {
		h.Set("Cache-Control", "private, no-cache")
	}
	for _, name := range []string{"Cdn-Cache-Control", "Surrogate-Control", "Expires", "Alt-Svc"} {
		h.Del(name)
	}
	h.Set("X-Robots-Tag", "noindex")
	if res.StatusCode == http.StatusBadGateway && res.ContentLength == int64(len(nobody)) {
		text := "Nothing answers on port " + strconv.Itoa(port) + " of the sandbox. The program must run there and listen on 127.0.0.1 or 0.0.0.0.\n"
		_ = res.Body.Close()
		res.Body, res.ContentLength = io.NopCloser(strings.NewReader(text)), int64(len(text))
		h.Set("Content-Length", strconv.Itoa(len(text)))
	}
}
