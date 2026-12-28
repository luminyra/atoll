package http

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

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
)

const (
	// maxVisits bounds concurrent proxied preview requests.
	maxVisits = 512
	// nobody is the agent's answer when nothing listens on a port.
	nobody = "Bad Gateway\n"
)

// Recheck is how often a long-lived preview connection is re-checked.
// Tests shorten it.
var Recheck = 30 * time.Second

// PreviewHandler serves sandbox previews, each on its own subdomain beneath
// Config.PreviewURL.
func PreviewHandler(svc *sandboxes.Service) http.Handler {
	q := svc.Queries()
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		DisableCompression:  true,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
	slots := make(chan struct{}, maxVisits)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := svc.PreviewSite()
		if site == nil {
			http.NotFound(w, r)
			return
		}
		id, ok := strings.CutSuffix(strings.ToLower(r.Host), "."+site.Host)
		if u, err := uuid.Parse(id); !ok || err != nil || u.String() != id {
			http.NotFound(w, r)
			return
		}
		origin := site.Origin(id)
		if strings.HasPrefix(r.URL.Path, sandbox.PreviewPath) {
			openVisit(q, *site, w, r, id)
			return
		}
		if Foreign(r, origin) {
			say(w, http.StatusForbidden, "Another site may not send this request to a preview.")
			return
		}
		if Dots(r.URL.Path) {
			say(w, http.StatusBadRequest, "The path must not have . or .. in it.")
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-r.Context().Done():
			return
		}
		secret := previewSecret(*site, r)
		v, ok := admitVisit(q, w, r, id, secret)
		if !ok {
			return
		}
		target, err := q.PreviewRoute(r.Context(), v.Lease.ExternalID, v.Port)
		if err != nil {
			slog.WarnContext(r.Context(), "atoll cannot reach a port of a sandbox", slog.String("lease", v.Lease.ID), slog.Any("error", err))
			say(w, http.StatusBadGateway, "The sandbox cannot be reached right now.")
			return
		}
		ctx, stop := context.WithDeadline(r.Context(), v.Expires)
		defer stop()
		go watchVisit(q, ctx, stop, Recheck, id, secret)
		(&httputil.ReverseProxy{
			Transport:     transport,
			FlushInterval: -1,
			Rewrite:       func(p *httputil.ProxyRequest) { RewritePreview(*site, p, target, origin, v.Port) },
			ModifyResponse: func(res *http.Response) error {
				RewritePreviewResponse(*site, res, v.Port)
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

func say(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

func openVisit(q *sandboxes.Queries, site sandbox.PreviewSite, w http.ResponseWriter, r *http.Request, id string) {
	if r.URL.Path != sandbox.OpenPath || r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	secret := r.URL.Query().Get("token")
	v, ok := admitVisit(q, w, r, id, secret)
	if !ok {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: site.CookieName(), Value: secret, Path: "/", Expires: v.Expires,
		HttpOnly: true, Secure: site.Scheme == "https", SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func admitVisit(q *sandboxes.Queries, w http.ResponseWriter, r *http.Request, id, secret string) (v sandbox.Visited, ok bool) {
	err := sandbox.ErrUnauthenticated
	if secret != "" {
		err = sandboxes.Poll(r.Context(), sandbox.HeldFor, func() (bool, error) {
			var err error
			v, err = q.Visit(r.Context(), id, secret)
			return !v.Lease.Held(time.Now()), err
		})
	}
	now := time.Now()
	switch {
	case errors.Is(err, sandbox.ErrUnauthenticated):
		say(w, http.StatusUnauthorized, "This preview is not open to you, or not any more. Ask for a new link.")
	case err != nil:
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "atoll cannot look up a preview", slog.Any("error", err))
		}
		say(w, http.StatusServiceUnavailable, "Previews are not available right now.")
	case v.Lease.Held(now):
		say(w, http.StatusServiceUnavailable, "The sandbox is being checked. Try again in a moment.")
	case !v.Lease.Usable(now):
		say(w, http.StatusGone, "The sandbox of this preview has ended.")
	default:
		return v, true
	}
	return v, false
}

func watchVisit(q *sandboxes.Queries, ctx context.Context, stop context.CancelFunc, every time.Duration, id, secret string) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		v, err := q.Visit(ctx, id, secret)
		now := time.Now()
		if errors.Is(err, sandbox.ErrUnauthenticated) || err == nil && !v.Lease.Usable(now) && !v.Lease.Held(now) {
			stop()
			return
		}
	}
}

func previewSecret(site sandbox.PreviewSite, r *http.Request) string {
	c, err := r.Cookie(site.CookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

// Foreign reports whether a cross-origin/neighbor page sent the request.
func Foreign(r *http.Request, origin string) bool {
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

// Dots reports whether a path contains a "." or ".." segment.
func Dots(p string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }), func(s string) bool { return s == "." || s == ".." })
}

// RewritePreview rewrites an outbound proxy request to target the sandbox port
// as localhost and strips the preview cookie.
func RewritePreview(site sandbox.PreviewSite, r *httputil.ProxyRequest, to sandboxes.Route, origin string, port int) {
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
	var kept []string
	for _, line := range out.Header.Values("Cookie") {
		for c := range strings.SplitSeq(line, ";") {
			c = strings.TrimSpace(c)
			if name, _, _ := strings.Cut(c, "="); c != "" && strings.TrimSpace(name) != site.CookieName() {
				kept = append(kept, c)
			}
		}
	}
	out.Header.Del("Cookie")
	if len(kept) > 0 {
		out.Header.Set("Cookie", strings.Join(kept, "; "))
	}
	maps.Copy(out.Header, to.Header)
}

// RewritePreviewResponse rewrites localhost redirects, scopes cookies, sets
// no-cache/noindex headers, and improves the empty-port 502 message.
func RewritePreviewResponse(site sandbox.PreviewSite, res *http.Response, port int) {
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
		parts := slices.DeleteFunc(strings.Split(c, ";"), func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return strings.EqualFold(strings.TrimSpace(name), "domain")
		})
		if name, _, _ := strings.Cut(c, "="); strings.TrimSpace(name) != site.CookieName() && len(parts) > 0 {
			h.Add("Set-Cookie", strings.Join(parts, ";"))
		}
	}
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
