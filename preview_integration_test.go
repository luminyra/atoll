//go:build integration

package atoll

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	porthttp "github.com/luminyra/atoll/internal/port/http"
	"github.com/luminyra/isle"
)

// TestPreview goes the way of a browser: the link, the cookie, the pages, a
// WebSocket, and the end of it.
func TestPreview(t *testing.T) {
	defer func(d time.Duration) { porthttp.Recheck = d }(porthttp.Recheck)
	porthttp.Recheck = 50 * time.Millisecond
	ctx := t.Context()
	program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			c, rw, _ := http.NewResponseController(w).Hijack()
			defer c.Close()
			_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			for {
				line, err := rw.ReadString('\n')
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, "echo "+line)
			}
		}
		if r.URL.Path == "/proxy/4000/" {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		w.Header().Set("Set-Cookie", "app=1; Domain=preview.localhost")
		fmt.Fprintf(w, "%s %s host=%s cookie=%s", r.Method, r.URL, r.Host, r.Header.Get("Cookie"))
	}))
	defer program.Close()
	p := newFake()
	p.program, _ = url.Parse(program.URL)
	s := ready(t, p, Config{PreviewURL: "http://*.preview.localhost:9150"})
	l := begin(t, s, "alice", "one")
	if _, err := s.Preview(ctx, "alice", l.ID, 3000, 0); !errors.Is(err, ErrDenied) {
		t.Fatalf("a template without previews: %v", err)
	}
	with := build
	with.Previews = true
	if n, err := s.Publish(ctx, "op", with); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if o, err := s.Offers(ctx, "alice"); err != nil || !o[0].Previews {
		t.Error(o, err)
	}
	l = begin(t, s, "alice", "two")
	if _, err := s.Preview(ctx, "alice", l.ID, 44772, 0); !errors.Is(err, isle.ErrInvalid) {
		t.Errorf("the agent's port: %v", err)
	}
	if _, err := s.Preview(ctx, "bob", l.ID, 3000, 0); !errors.Is(err, ErrDenied) {
		t.Errorf("somebody else: %v", err)
	}
	link, err := s.Preview(ctx, "alice", l.ID, 3000, 24*time.Hour)
	if err != nil || link.Expires.After(l.MaxExpires.Add(time.Second)) {
		t.Fatalf("%+v %v", link, err)
	}
	other, err := s.Preview(ctx, "alice", l.ID, 4000, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	h := s.PreviewHandler()
	visit := func(target, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, nil)
		if cookie != "" {
			r.Header.Set("Cookie", "mine=1; "+cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	enter := func(link Preview) (site, cookie string) {
		t.Helper()
		w := visit(link.URL, "")
		site, _, _ = strings.Cut(link.URL, "/.atoll/")
		c := w.Result().Cookies()
		if w.Code != 303 || w.Header().Get("Location") != "/" || len(c) != 1 || !c[0].HttpOnly || c[0].Domain != "" || c[0].SameSite != http.SameSiteLaxMode {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
		return site, c[0].Name + "=" + c[0].Value
	}
	site, cookie := enter(link)
	otherSite, otherCookie := enter(other)
	w := visit(site+"/a?b=1", cookie)
	if w.Code != 200 || w.Body.String() != "GET /proxy/3000/a?b=1 host=localhost:3000 cookie=mine=1" || w.Header().Get("Set-Cookie") != "app=1" {
		t.Errorf("%d %s %v", w.Code, w.Body, w.Header())
	}
	if w := visit(otherSite+"/", otherCookie); w.Code != 502 || !strings.Contains(w.Body.String(), "Nothing answers on port 4000") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"no cookie": visit(site+"/", ""), "another preview's": visit(site+"/", otherCookie), "a bad token": visit(site+"/.atoll/open?token=x", ""), "no token": visit(site+"/.atoll/open", ""),
	} {
		if w.Code != 401 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}

	// Neither the list nor the database has the secret.
	list, err := s.Previews(ctx, "alice", l.ID)
	if err != nil || len(list) != 2 || list[0].URL != "" || list[0].ID != link.ID {
		t.Errorf("%+v %v", list, err)
	}
	_, secret, _ := strings.Cut(cookie, "=")
	if n, err := s.db.Get[int](ctx, "SELECT count(*) FROM previews p WHERE p::text LIKE '%"+secret+"%'"); err != nil || n != 0 {
		t.Error("the secret is stored", err)
	}

	// A connection that stays open.
	server := httptest.NewServer(h)
	defer server.Close()
	c, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nCookie: %s\r\n\r\n", strings.TrimPrefix(site, "http://"), site, cookie)
	in := bufio.NewReader(c)
	if line, err := in.ReadString('\n'); err != nil || !strings.Contains(line, "101") {
		t.Fatal(line, err)
	}
	fmt.Fprint(c, "hello\n")
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "echo hello\n" {
			break
		}
	}

	if err := s.ClosePreview(ctx, "bob", l.ID, link.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("somebody else closes it: %v", err)
	}
	if err := s.ClosePreview(ctx, "alice", l.ID, link.ID); err != nil {
		t.Fatal(err)
	}
	if w := visit(site+"/", cookie); w.Code != 401 {
		t.Errorf("a closed preview: %d", w.Code)
	}
	if _, err := in.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Errorf("a connection outlives its preview: %v", err)
	}
	execute(t, s, "UPDATE previews SET expires_at=now()-interval '1 second' WHERE id=$1", other.ID)
	if w := visit(otherSite+"/", otherCookie); w.Code != 401 {
		t.Errorf("an expired preview: %d", w.Code)
	}

	for range maxPreviews {
		if link, err = s.Preview(ctx, "alice", l.ID, 3000, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Preview(ctx, "alice", l.ID, 3000, 0); !errors.Is(err, ErrQuota) {
		t.Errorf("one too many: %v", err)
	}
	site, cookie = enter(link)
	if err := s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	if w := visit(site+"/", cookie); w.Code != 410 {
		t.Errorf("a stopped sandbox: %d", w.Code)
	}
}

// TestPreviewOfDeletedCaller has Ward delete somebody whose previews are open:
// neither the link, nor its cookie, nor a connection leads anywhere after it.
func TestPreviewOfDeletedCaller(t *testing.T) {
	defer func(d time.Duration) { porthttp.Recheck = d }(porthttp.Recheck)
	porthttp.Recheck = 50 * time.Millisecond
	ctx := t.Context()
	program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			c, _, _ := http.NewResponseController(w).Hijack()
			defer c.Close()
			_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_, _ = io.Copy(io.Discard, c)
		}
	}))
	defer program.Close()
	p := newFake()
	p.program, _ = url.Parse(program.URL)
	s := ready(t, p, Config{PreviewURL: "http://*.preview.localhost:9150"})
	with := build
	with.Previews = true
	if _, err := s.Publish(ctx, "op", with); err != nil {
		t.Fatal(err)
	}
	h := s.PreviewHandler()
	visit := func(target, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, nil)
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	type page struct{ link, site, cookie string }
	open := func(who string) (lease string, out page) {
		t.Helper()
		l := begin(t, s, who, "one")
		link, err := s.Preview(ctx, who, l.ID, 3000, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		c := visit(link.URL, "").Result().Cookies()
		if len(c) != 1 {
			t.Fatal(c)
		}
		out = page{link: link.URL, cookie: c[0].Name + "=" + c[0].Value}
		out.site, _, _ = strings.Cut(link.URL, "/.atoll/")
		if w := visit(out.site+"/", out.cookie); w.Code != 200 {
			t.Fatalf("before: %d", w.Code)
		}
		return l.ID, out
	}
	lease, alices := open("alice")
	_, bobs := open("bob")
	server := httptest.NewServer(h)
	defer server.Close()
	c, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nCookie: %s\r\n\r\n", strings.TrimPrefix(alices.site, "http://"), alices.site, alices.cookie)
	in := bufio.NewReader(c)
	if line, err := in.ReadString('\n'); err != nil || !strings.Contains(line, "101") {
		t.Fatal(line, err)
	}

	if err := s.CallerDeleted(ctx, "app", "alice", time.Now()); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		if w := visit(alices.link, ""); w.Code != 410 || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s, the link: %d", when, w.Code)
		}
		if w := visit(alices.site+"/", alices.cookie); w.Code != 410 {
			t.Errorf("%s, the cookie: %d", when, w.Code)
		}
		if link, err := s.Preview(ctx, "alice", lease, 3000, time.Hour); !errors.Is(err, ErrStale) {
			t.Errorf("%s, a new link: %+v, %v", when, link, err)
		}
	}
	// At once, while the sandbox is still there, and once it is gone.
	check("before the sandbox is gone")
	if _, err := io.Copy(io.Discard, in); err != nil {
		t.Errorf("a connection outlives its owner: %v", err)
	}
	sweep(t, s)
	sweep(t, s)
	check("after")
	if w := visit(bobs.site+"/", bobs.cookie); w.Code != 200 {
		t.Errorf("somebody else's: %d", w.Code)
	}
}
