package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPreviewSocketServerPreservesRequestMetadataAndCleansUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview.sock")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join([]string{
			r.Host,
			r.Header.Get("Cookie"),
			r.Header.Get("Origin"),
			r.URL.Path,
		}, "\n"))
	})
	server := newPreviewSocketServer(path, &http.Server{Handler: handler})
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := server.Addr(); got == nil || got.String() != path {
		t.Fatalf("socket address = %v, want %q", got, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket mode = %o, want 600", got)
	}

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return net.Dial("unix", path)
		},
	}}
	req, err := http.NewRequest(http.MethodGet, "http://tenant.preview.example/page?q=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Origin", "https://tenant.preview.example")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := "tenant.preview.example\nsession=secret\nhttps://tenant.preview.example\n/page"
	if string(body) != want {
		t.Fatalf("request metadata = %q, want %q", body, want)
	}

	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after shutdown = %v, want not found", err)
	}
}

func TestPreviewSocketServerRejectsActiveAndRemovesStaleSockets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preview.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	active := newPreviewSocketServer(path, &http.Server{Handler: http.NotFoundHandler()})
	if err := active.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("active socket error = %v", err)
	}
	_ = listener.Close()

	stale := newPreviewSocketServer(path, &http.Server{Handler: http.NotFoundHandler()})
	if err := stale.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewSocketServerRejectsUnsafeParentAndPath(t *testing.T) {
	t.Run("missing parent", func(t *testing.T) {
		server := newPreviewSocketServer(filepath.Join(t.TempDir(), "missing", "preview.sock"), &http.Server{})
		if err := server.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "parent") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("world writable parent", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		server := newPreviewSocketServer(filepath.Join(dir, "preview.sock"), &http.Server{})
		if err := server.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "writable") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("non socket path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "preview.sock")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		server := newPreviewSocketServer(path, &http.Server{})
		if err := server.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "not a Unix socket") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestPreviewSocketServerWaitReportsServeError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview.sock")
	server := newPreviewSocketServer(path, &http.Server{Handler: http.NotFoundHandler()})
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-server.done:
	case <-time.After(time.Second):
		t.Fatal("server did not stop")
	}
	if err := server.Wait(); err != nil {
		t.Fatalf("wait = %v", err)
	}
}
