package cubesandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"uuid"

	"github.com/luminyra/isle"
)

func testGuest(t *testing.T, origin string, limit int64) *guestOps {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return newGuestOps(client, func(ctx context.Context, id, method, path string, q url.Values, r io.Reader) (*http.Request, error) {
		if id != "sandbox" {
			return nil, isle.ErrMissing
		}
		req, e := http.NewRequestWithContext(ctx, method, origin+path+"?"+q.Encode(), r)
		if e == nil {
			req.Header.Set("X-Access-Token", "guest-test")
		}
		return req, e
	}, limit)
}
func TestGuestFrames(t *testing.T) {
	f := func(flag byte, s string) []byte { b := connectFrame([]byte(s)); b[0] = flag; return b }
	start := f(0, `{"event":{"start":{"pid":123}}}`)
	data := f(0, `{"event":{"data":{"stdout":"AP8="}}}`)
	end := f(0, `{"event":{"end":{"exited":true,"exitCode":7}}}`)
	trailer := f(2, "{}")
	join := func(bs ...[]byte) []byte { return bytes.Join(bs, nil) }
	out, _, code, err := readGuestProcess(bytes.NewReader(join(start, data, end, trailer)), 2, false)
	if err != nil || code != 7 || !bytes.Equal(out, []byte{0, 255}) {
		t.Fatal(out, code, err)
	}
	badLen := make([]byte, 5)
	binary.BigEndian.PutUint32(badLen[1:], 1<<25)
	for _, tc := range []struct {
		b   []byte
		err error
	}{{join(start, end), isle.ErrUnknown}, {join(start, trailer), isle.ErrUnknown}, {join(start, data, end, f(2, `{"error":{"code":"internal"}}`)), isle.ErrUnknown}, {join(start, data, data, end, trailer), isle.ErrTooLarge}, {join(badLen), isle.ErrTooLarge}} {
		if _, _, _, err := readGuestProcess(bytes.NewReader(tc.b), 2, false); !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
	}
}
func TestGuestFileProtocol(t *testing.T) {
	body := []byte{0, 255, 128}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" || r.Header.Get("X-Access-Token") != "guest-test" {
			t.Error("wrong credentials")
		}
		switch r.URL.Path {
		case "/files":
			if r.URL.Query().Get("username") != "nobody" || r.URL.Query().Get("path") != "/work/name" {
				t.Error(r.URL.Query())
			}
			if r.Method == "POST" {
				m, e := r.MultipartReader()
				if e != nil {
					t.Error(e)
					return
				}
				part, e := m.NextPart()
				if e != nil {
					t.Error(e)
					return
				}
				b, e := io.ReadAll(part)
				if e != nil || part.FormName() != "file" || !bytes.Equal(b, body) {
					t.Error(b, e)
				}
				if _, e = m.NextPart(); e != io.EOF {
					t.Error(e)
				}
			} else {
				w.Write(body)
			}
		case "/filesystem.Filesystem/ListDir":
			if u, _, ok := r.BasicAuth(); !ok || u != "nobody" {
				t.Error("guest identity")
			}
			fmt.Fprint(w, `{"entries":[{"name":"name","path":"/work/name","size":"3","type":"FILE_TYPE_FILE","modifiedTime":"2026-01-01T00:00:00Z"}]}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	g := testGuest(t, srv.URL, 100)
	if e := g.uploadStaged(t.Context(), "sandbox", "/work/name", bytes.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	r, e := g.Download(t.Context(), "sandbox", "/work/name")
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	b, e := io.ReadAll(r)
	if e != nil || !bytes.Equal(b, body) {
		t.Fatal(b, e)
	}
	fs, e := g.List(t.Context(), "sandbox", "/work")
	if e != nil || len(fs) != 1 || fs[0].Size != 3 {
		t.Fatal(fs, e)
	}
	if _, e = readGuestList(strings.NewReader(`{"entries":[{"name":"bad","path":"/tmp/bad"}]}`), "/work"); !errors.Is(e, isle.ErrUnknown) {
		t.Fatal(e)
	}
}

// Set only for a disposable official Cube envd listening on loopback, with
// /work writable by nobody. This verifies the guest transport, not KVM or CubeAPI.
func TestGuestEnvd(t *testing.T) {
	origin := os.Getenv("ATOLL_TEST_CUBE_ENVD_ORIGIN")
	if origin == "" {
		t.Skip("requires a disposable local envd")
	}
	u, e := url.Parse(origin)
	if e != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected loopback envd")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	g := testGuest(t, origin, 128)
	id := "sandbox"
	name := "/work/check-" + uuid.NewV7().String()
	body := []byte{0, 255, 10}
	if err := g.Upload(ctx, id, name, bytes.NewReader(body)); err != nil {
		t.Fatal("upload", err)
	}
	defer g.Remove(ctx, id, name)
	interrupted := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := g.Upload(ctx, id, name, interrupted); err == nil {
		t.Fatal("interrupted stream succeeded")
	}
	r, err := g.Download(ctx, id, name)
	if err != nil {
		t.Fatal("download", err)
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(b, body) {
		t.Fatal(b, err)
	}
	fs, err := g.List(ctx, id, "/work")
	if err != nil || len(fs) == 0 {
		t.Fatal("list", fs, err)
	}
	await := func(cmd string) isle.CommandStatus {
		t.Helper()
		for {
			st, err := g.Status(ctx, id, cmd)
			if err != nil {
				t.Fatal("status", err)
			}
			if !st.Running {
				return st
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	run := func(line string, timeout time.Duration) string {
		t.Helper()
		cmd, e := g.Start(ctx, id, isle.Command{Line: line, Timeout: timeout})
		if e != nil {
			t.Fatal("start", e)
		}
		return cmd
	}
	cmd := run("id -u; printf CUBE; exit 7", time.Second*4)
	// A fresh controller uses the same guest connection and durable command ID.
	g = testGuest(t, origin, 128)
	if st := await(cmd); st.Exit != 7 {
		t.Fatal(st)
	}
	b, err = g.Output(ctx, id, cmd, 1, 50)
	if err != nil || string(b) != "5534\nCUBE" {
		t.Fatalf("output %q %v", b, err)
	}
	cmd = run("sleep 30", time.Second*10)
	if err = g.Cancel(ctx, id, cmd); err != nil {
		t.Fatal("cancel", err)
	}
	if st := await(cmd); st.Exit != -1 {
		t.Fatal(st)
	}
	cmd = run("sleep 30", time.Second)
	if st := await(cmd); st.Exit != -1 {
		t.Fatal("timeout", st)
	}
	cmd = run("yes", time.Second*5)
	if st := await(cmd); st.Exit != -1 {
		t.Fatal("overflow", st)
	}
	b, err = g.Output(ctx, id, cmd, 128, 2)
	if err != nil || len(b) != 1 {
		t.Fatal(b, err)
	}
	if err := g.Remove(ctx, id, name); err != nil {
		t.Fatal(err)
	}
	if r, err := g.Download(ctx, id, name); !errors.Is(err, isle.ErrMissing) {
		if r != nil {
			r.Close()
		}
		t.Fatalf("file after removal: %v", err)
	}
}
