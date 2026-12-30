package atoll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(Config{URL: srv.URL + "/", Token: func(context.Context) (string, error) { return "tok", nil }, Retry: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func write(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

func hangUp(w http.ResponseWriter) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	conn.Close()
}

func TestNew(t *testing.T) {
	token := func(context.Context) (string, error) { return "", nil }
	for _, u := range []string{"", "atoll", "ftp://a", "https://", "https://a/path", "https://a?x=1", "https://u:p@a", "https://a#f"} {
		if _, err := New(Config{URL: u, Token: token}); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	if _, err := New(Config{URL: "https://a"}); err == nil {
		t.Error("no token accepted")
	}
}

// TestRepeats checks that calls survive a restart of atoll, and that a
// repeated creation keeps its key.
func TestRepeats(t *testing.T) {
	var keys []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		if r.Method == http.MethodPost {
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"template":"build","ttl_seconds":2,"env":{"A":"b"}}` {
				t.Errorf("body %s", b)
			}
			switch len(keys) {
			case 1:
				hangUp(w)
			case 2:
				write(w, 502, "bad gateway")
			default:
				write(w, 201, `{"id":"s1","state":"queued"}`)
			}
			return
		}
		write(w, 200, `{"id":"s1","state":"running"}`)
	})
	s, err := c.Create(t.Context(), Order{Template: "build", TTL: 1500 * time.Millisecond, Env: map[string]string{"A": "b"}})
	if err != nil || s.ID() != "s1" {
		t.Fatal(s, err)
	}
	if len(keys) != 3 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("keys %q", keys)
	}
}

func TestErrors(t *testing.T) {
	calls := 0
	status, body := 0, ""
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		write(w, status, body)
	})
	c.retry = 700 * time.Millisecond
	for _, tc := range []struct {
		status int
		want   error
	}{{400, ErrInvalid}, {401, ErrUnauthenticated}, {403, ErrDenied}, {404, ErrNotFound}, {409, ErrStale}, {429, ErrLimit}, {503, ErrUnavailable}} {
		calls, status, body = 0, tc.status, `{"title":"T","detail":"says why"}`
		_, err := c.Create(t.Context(), Order{Template: "x"})
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "says why") || calls != 1 {
			t.Errorf("%d: %v after %d calls", tc.status, err, calls)
		}
	}
	calls, body = 0, "not json"
	if _, err := c.Sandboxes(t.Context()); !errors.Is(err, ErrUnavailable) || calls < 2 {
		t.Errorf("a read: %v after %d calls", err, calls)
	}
	// Told to stop, a call does not wait for the next try.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	c.retry = time.Minute
	started := time.Now()
	if _, err := c.Sandboxes(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second {
		t.Errorf("canceled: %v", err)
	}
	calls = 0
	c.token = func(context.Context) (string, error) { return "", errors.New("no key") }
	if _, err := c.Sandboxes(t.Context()); err == nil || !strings.Contains(err.Error(), "no key") || calls != 0 {
		t.Errorf("without a token: %v", err)
	}
}

// TestTokenStays checks that a redirect does not take the token elsewhere.
func TestTokenStays(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed a redirect") }))
	defer other.Close()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	if _, err := c.Templates(t.Context()); err == nil {
		t.Error("a redirect is no answer")
	}
}

// TestCreateStops checks that a sandbox that does not come up in time, or at
// all, is not left behind.
func TestCreateStops(t *testing.T) {
	for _, state := range []string{"starting", "ended"} {
		var stopped atomic.Bool
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				stopped.Store(true)
				w.WriteHeader(204)
				return
			}
			write(w, 200, `{"id":"s1","state":"`+state+`","end_reason":"network_unenforced"}`)
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := c.Create(ctx, Order{Template: "x"})
		cancel()
		if err == nil || !stopped.Load() || state == "ended" && !strings.Contains(err.Error(), "network_unenforced") {
			t.Errorf("%s: %v, stopped %v", state, err, stopped.Load())
		}
	}
}

// With a key of the caller's, another process may use the sandbox: a creation
// that is canceled leaves it.
func TestCreateWithKeyLeaves(t *testing.T) {
	for _, state := range []string{"starting", "stopping"} {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				t.Errorf("%s: stopped the sandbox", state)
			}
			if r.Method == http.MethodPost && r.Header.Get("Idempotency-Key") != "shared" {
				t.Errorf("key %q", r.Header.Get("Idempotency-Key"))
			}
			write(w, 200, `{"id":"s1","state":"`+state+`"}`)
		})
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		_, err := c.Create(ctx, Order{Template: "x", Key: "shared"})
		cancel()
		if err == nil {
			t.Errorf("%s: no error", state)
		}
	}
}

func TestRealPath(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Method + " " + r.URL.RequestURI(); got != "GET /v1/leases/s1/files/real?path=%2Fwork%2Fa+b" {
			t.Error(got)
		}
		write(w, 200, `{"path":"/work/c"}`)
	})
	if p, err := c.Sandbox("s1").RealPath(t.Context(), "/work/a b"); err != nil || p != "/work/c" {
		t.Errorf("%q, %v", p, err)
	}
}

// TestStream reads an output that comes in pieces, over connections that
// break, whatever its bytes.
func TestStream(t *testing.T) {
	want := bytes.Repeat([]byte("a line \x00\xff\n"), 20_000)
	n := 0
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/leases/s1/commands/c1/output" {
			t.Errorf("path %s", r.URL.Path)
		}
		if n++; n%3 == 2 {
			hangUp(w)
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		to := min(from+70_000, len(want))
		_ = json.NewEncoder(w).Encode(Output{Data: want[from:to], Cursor: int64(to), Done: to == len(want)})
	})
	r := c.Sandbox("s1").Command("c1").Stream(t.Context(), 0)
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%d of %d bytes, %v", len(got), len(want), err)
	}
	r = c.Sandbox("s1").Command("c1").Stream(t.Context(), 0)
	r.Close()
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("closed: %v", err)
	}
}

func TestCommands(t *testing.T) {
	polls := 0
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "POST /v1/leases/s1/commands":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"command":"make","dir":"/work","env":{"A":"b"},"timeout_seconds":1}` || r.Header.Get("Idempotency-Key") != "mine" {
				t.Errorf("start %s, key %q", b, r.Header.Get("Idempotency-Key"))
			}
			write(w, 201, `{"id":"c1","state":"running"}`)
		case "GET /v1/leases/s1/commands/c1?wait=30s":
			if polls++; polls < 3 {
				write(w, 200, `{"id":"c1","state":"running"}`)
				return
			}
			write(w, 200, `{"id":"c1","state":"failed","exit_code":3}`)
		case "GET /v1/leases/s1/commands/c1?wait=0s":
			write(w, 200, `{"id":"c1","state":"starting"}`)
		case "GET /v1/leases/s1/commands":
			write(w, 200, `{"commands":[{"id":"c1"}]}`)
		case "POST /v1/leases/s1/commands/c1/cancel":
			w.WriteHeader(204)
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	s := c.Sandbox("s1")
	k, err := s.Start(t.Context(), Run{Command: "make", Dir: "/work", Env: map[string]string{"A": "b"}, Timeout: 10 * time.Millisecond, Key: "mine"})
	if err != nil || k.ID() != "c1" {
		t.Fatal(k, err)
	}
	if r, err := k.Result(t.Context()); err != nil || r.Done() {
		t.Error(r, err)
	}
	if r, err := k.Wait(t.Context()); err != nil || r.State != CommandFailed || *r.ExitCode != 3 {
		t.Error(r, err)
	}
	if l, err := s.Commands(t.Context()); err != nil || len(l) != 1 {
		t.Error(l, err)
	}
	if err := k.Cancel(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestFiles(t *testing.T) {
	const path = "/work/a dir/文件?&#"
	var seen []string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method)
		if r.URL.Path == "/v1/leases/s1/files/list" {
			if r.URL.Query().Get("dir") != "/work" {
				t.Errorf("%s", r.URL)
			}
			write(w, 200, `{"files":[{"path":"/work/a","size":2}]}`)
			return
		}
		if r.URL.Path != "/v1/leases/s1/files" || r.URL.Query().Get("path") != path {
			t.Errorf("%s", r.URL)
		}
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			if len(b) > 0 && string(b) != "content" || r.ContentLength != int64(len(b)) || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Errorf("upload %q, length %d", b, r.ContentLength)
			}
			w.WriteHeader(204)
		case http.MethodGet:
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "part")
		case http.MethodDelete:
			w.WriteHeader(204)
		}
	})
	s := c.Sandbox("s1")
	name := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(name, []byte("xcontent"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	for _, r := range []io.Reader{strings.NewReader("content"), strings.NewReader(""), f} {
		if err := s.Upload(t.Context(), path, r); err != nil {
			t.Error(err)
		}
	}
	r, err := s.Download(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, err := io.ReadAll(r); err == nil {
		t.Errorf("a download that breaks off looks whole: %q", b)
	}
	if err := s.Remove(t.Context(), path); err != nil {
		t.Error(err)
	}
	if l, err := s.Files(t.Context(), "/work"); err != nil || len(l) != 1 || l[0].Size != 2 {
		t.Error(l, err)
	}
	if want := []string{"PUT", "PUT", "PUT", "GET", "DELETE", "GET"}; !slices.Equal(seen, want) {
		t.Errorf("calls %q", seen)
	}
}

func TestSandboxes(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/templates":
			write(w, 200, `{"templates":[{"name":"build","version":2,"domains":["example.com"]}]}`)
		case "GET /v1/leases":
			if r.URL.RawQuery != "" {
				t.Errorf("unexpected list filter: %s", r.URL.RawQuery)
			}
			write(w, 200, `{"leases":[{"id":"s1","state":"ended","end_reason":"expired"}]}`)
		case "POST /v1/leases/s1/extend":
			if b, _ := io.ReadAll(r.Body); string(b) != `{"ttl_seconds":60}` {
				t.Errorf("extend %s", b)
			}
			write(w, 200, `{"id":"s1","state":"running"}`)
		case "DELETE /v1/leases/s1":
			w.WriteHeader(204)
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	if l, err := c.Templates(t.Context()); err != nil || len(l) != 1 || l[0].Version != 2 || l[0].Domains[0] != "example.com" {
		t.Error(l, err)
	}
	if l, err := c.Sandboxes(t.Context()); err != nil || len(l) != 1 || l[0].EndReason != "expired" {
		t.Error(l, err)
	}
	if i, err := c.Sandbox("s1").Extend(t.Context(), time.Minute); err != nil || i.State != Running {
		t.Error(i, err)
	}
	if err := c.Sandbox("s1").Stop(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestActiveSandboxes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
		err  error
	}{
		{"active", `{"active_only":true,"leases":[{"id":"starting","state":"starting"},{"id":"running","state":"running"},{"id":"stopping","state":"stopping"}]}`, []string{"starting", "running", "stopping"}, nil},
		{"empty", `{"active_only":true,"leases":[]}`, nil, nil},
		{"legacy", `{"leases":[{"id":"ended","state":"ended"}]}`, nil, errors.ErrUnsupported},
		{"unconfirmed", `{"active_only":false,"leases":[]}`, nil, errors.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/leases?active=true" || r.Header.Get("Authorization") != "Bearer tok" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				write(w, http.StatusOK, tc.body)
			})
			got, err := c.ActiveSandboxes(t.Context())
			if !errors.Is(err, tc.err) || err != nil && got != nil || len(got) != len(tc.want) {
				t.Fatalf("ActiveSandboxes = %v, %v", got, err)
			}
			for i, id := range tc.want {
				if got[i].ID != id {
					t.Errorf("lease %d = %q, want %q", i, got[i].ID, id)
				}
			}
		})
	}

	c := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) })
	if got, err := c.ActiveSandboxes(t.Context()); !errors.Is(err, ErrDenied) || got != nil {
		t.Fatalf("denied request = %v, %v", got, err)
	}
}

func TestPreviews(t *testing.T) {
	var calls atomic.Int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/leases/s1/previews":
			b, _ := io.ReadAll(r.Body)
			if calls.Add(1) > 1 {
				hangUp(w)
				return
			}
			if string(b) != `{"port":3000,"ttl_seconds":60}` {
				t.Errorf("%s", b)
			}
			write(w, 200, `{"id":"p","port":3000,"mode":"standalone","url":"https://p.preview.example/","expires_at":"2030-01-01T00:00:00Z"}`)
		case "GET /v1/leases/s1/previews":
			write(w, 200, `{"mode":"standalone","previews":[{"id":"p","port":3000}]}`)
		case "DELETE /v1/leases/s1/previews/p":
			w.WriteHeader(204)
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	s := c.Sandbox("s1")
	if p, err := s.Preview(t.Context(), 3000, time.Minute); err != nil || p.ID != "p" || p.Mode != "standalone" || p.URL == "" || p.ExpiresAt.Year() != 2030 {
		t.Errorf("%+v %v", p, err)
	}
	// A link that got lost is not made again.
	if _, err := s.Preview(t.Context(), 3000, 0); err == nil || calls.Load() != 2 {
		t.Errorf("%d calls, %v", calls.Load(), err)
	}
	if l, err := s.Previews(t.Context()); err != nil || len(l) != 1 || l[0].Port != 3000 || l[0].Mode != "standalone" {
		t.Error(l, err)
	}
	if err := s.ClosePreview(t.Context(), "p"); err != nil {
		t.Error(err)
	}
}

func TestEmptyPreviewMode(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, `{"mode":"disabled","previews":[]}`)
	})
	list, err := c.Sandbox("s1").ListPreviews(t.Context())
	if err != nil || list.Mode != "disabled" || len(list.Previews) != 0 {
		t.Fatal(list, err)
	}
}

func TestTemplateCredentials(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, `{"templates":[{"credentials":[{"header":"X-Proxy-Token","scheme":"bearer"}]}]}`)
	})
	templates, err := c.Templates(t.Context())
	if err != nil || len(templates) != 1 || len(templates[0].Credentials) != 1 {
		t.Fatal(templates, err)
	}
	if got := templates[0].Credentials[0]; got.Header != "X-Proxy-Token" || got.Scheme != "bearer" {
		t.Fatal(got)
	}
}
