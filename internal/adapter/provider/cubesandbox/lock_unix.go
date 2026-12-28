//go:build linux || darwin

package cubesandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The service and operator CLI may share this directory from different
// processes. Fixed lock stripes avoid leaving a lock file behind per lease.
func (p *Provider) lock(ctx context.Context, key string) (func(), error) {
	if e := p.ensureDir(); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(filepath.Join(p.stateDir, ".lock-"+fingerprint(key)[:2]), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) && !errors.Is(e, syscall.EINTR) {
			_ = f.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
