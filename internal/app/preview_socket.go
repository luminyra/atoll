package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// previewSocketServer exposes the already-authorized preview handler through
// a private Unix socket. It deliberately has no handler of its own. Keeping
// the socket endpoint as a thin transport means the Host, cookie, origin and
// per-request authorization checks stay in PreviewHandler.
type previewSocketServer struct {
	path   string
	server *http.Server
	done   chan struct{}

	mu      sync.Mutex
	bound   net.Addr
	err     error
	started bool
	owned   os.FileInfo
}

func newPreviewSocketServer(path string, server *http.Server) *previewSocketServer {
	if server == nil {
		panic("atoll: nil preview socket HTTP server")
	}
	return &previewSocketServer{path: path, server: server, done: make(chan struct{})}
}

func (s *previewSocketServer) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bound
}

func (s *previewSocketServer) Start(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return fmt.Errorf("preview socket %q already started", s.path)
	}
	if err := checkPreviewSocketParent(s.path); err != nil {
		return err
	}
	if err := preparePreviewSocketPath(s.path); err != nil {
		return err
	}
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return fmt.Errorf("listen on preview socket: %w", err)
	}
	if err := os.Chmod(s.path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.path)
		return fmt.Errorf("set preview socket permissions: %w", err)
	}
	info, err := os.Lstat(s.path)
	if err != nil {
		_ = ln.Close()
		_ = os.Remove(s.path)
		return fmt.Errorf("stat preview socket: %w", err)
	}
	s.started, s.bound, s.owned = true, ln.Addr(), info
	go func() {
		defer close(s.done)
		defer ln.Close()
		err := s.server.Serve(ln)
		if !errors.Is(err, http.ErrServerClosed) {
			s.mu.Lock()
			s.err = err
			s.mu.Unlock()
		}
	}()
	return nil
}

func (s *previewSocketServer) Wait() error {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *previewSocketServer) Shutdown(ctx context.Context) error {
	err := s.server.Shutdown(ctx)
	s.removeOwned()
	return err
}

func (s *previewSocketServer) Close() error {
	err := s.server.Close()
	s.removeOwned()
	return err
}

func (s *previewSocketServer) removeOwned() {
	s.mu.Lock()
	owned := s.owned
	s.owned = nil
	s.mu.Unlock()
	if owned == nil {
		return
	}
	current, err := os.Lstat(s.path)
	if err != nil || !os.SameFile(owned, current) {
		return
	}
	_ = os.Remove(s.path)
}

func checkPreviewSocketParent(path string) error {
	parent := filepath.Dir(path)
	info, err := os.Lstat(parent)
	if err != nil {
		return fmt.Errorf("preview socket parent: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("preview socket parent %q is a symlink", parent)
	}
	if !info.IsDir() {
		return fmt.Errorf("preview socket parent %q is not a directory", parent)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("preview socket parent %q is group/world writable", parent)
	}
	return nil
}

func preparePreviewSocketPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect preview socket: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("preview socket %q is a symlink", path)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("preview socket %q is not a Unix socket", path)
	}
	d := net.Dialer{Timeout: 200 * time.Millisecond}
	conn, dialErr := d.Dial("unix", path)
	if dialErr == nil {
		_ = conn.Close()
		return fmt.Errorf("preview socket %q is already in use", path)
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, syscall.ENOENT) {
		return fmt.Errorf("inspect existing preview socket: %w", dialErr)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale preview socket: %w", err)
	}
	return nil
}
