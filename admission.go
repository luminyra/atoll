package atoll

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/luminyra/cask"
)

// versionAge is how long the backend's version is taken for granted.
const versionAge = time.Minute

// backendVersion returns the version of the provider's software, asked at
// most once a versionAge.
func (s *Service) backendVersion(ctx context.Context) (string, error) {
	s.version.Lock()
	defer s.version.Unlock()
	if s.version.value != "" && time.Since(s.version.at) < versionAge {
		return s.version.value, nil
	}
	v, err := s.c.Provider.Version(ctx)
	if err != nil {
		return "", fmt.Errorf("atoll: backend version: %w", err)
	}
	s.version.value, s.version.at = v, time.Now()
	return v, nil
}

// open returns ErrClosed unless the latest Verify of this backend, in this
// version and with these denied networks, found that sandboxes reach neither
// denied networks nor each other and that their processes and memory are
// limited; the disk is limited too, or a partition of its own; and it has
// room.
func (s *Service) open(ctx context.Context) error {
	_, err := s.closed(ctx)
	return err
}

// Admits returns nil when atoll would admit a lease that fits, and else why
// not.
func (s *Service) Admits(ctx context.Context) error { return s.open(ctx) }

// closed is open, with the reason for metrics.
func (s *Service) closed(ctx context.Context) (string, error) {
	v, err := s.backendVersion(ctx)
	if err != nil {
		return "backend", err
	}
	type found struct{ Contained, Disk bool }
	last, err := s.db.Get[found](ctx, `SELECT network AND peers AND resources AS contained,disk FROM verifications WHERE backend=@backend AND backend_version=@version AND denied_hash=@denied
 ORDER BY created_at DESC, id DESC LIMIT 1`, cask.Args{"backend": s.backend, "version": v, "denied": s.deniedHash})
	if err != nil && !errors.Is(err, cask.ErrNotFound) {
		return "", err
	}
	if !last.Contained {
		return "unverified", refuse(ErrClosed, "an operator must run atoll verify first, and it must pass")
	}
	if !last.Disk && !s.c.Disk.Separate {
		return "unverified", refuse(ErrClosed, "an operator must confirm with disk.separate_partition that sandboxes cannot fill the machine's own disk")
	}
	if s.c.Disk.Interval <= 0 {
		return "", nil
	}
	free, known, err := s.FreeDisk(ctx)
	switch {
	case err != nil:
		return "", err
	case !known:
		return "disk", refuse(ErrClosed, "the free disk space is not known; try again in a minute")
	case free < s.c.Disk.MinFreeMiB:
		return "disk", refuse(ErrClosed, "the disk is nearly full")
	}
	return "", nil
}

// admitsCredentials returns ErrClosed unless Verify found that the backend
// hands a credential to its host alone, and atoll has the values.
func (s *Service) admitsCredentials(ctx context.Context, list []Credential) error {
	if len(list) == 0 {
		return nil
	}
	if _, err := s.credentials(list); err != nil {
		slog.ErrorContext(ctx, "atoll cannot make a sandbox with credentials", slog.Any("error", err))
		return refuse(ErrClosed, "the template's credentials are not configured; an operator must add them")
	}
	version, err := s.backendVersion(ctx)
	if err != nil {
		return err
	}
	held, err := s.db.Get[bool](ctx, `SELECT credentials FROM verifications WHERE backend=@backend AND backend_version=@version AND denied_hash=@denied
 ORDER BY created_at DESC, id DESC LIMIT 1`, cask.Args{"backend": s.backend, "version": version, "denied": s.deniedHash})
	if err != nil && !errors.Is(err, cask.ErrNotFound) {
		return err
	}
	if !held {
		return refuse(ErrClosed, "an operator must run atoll verify first, and find that credentials are safe")
	}
	return nil
}

// FreeDisk returns the last reading of the free disk space under the
// sandboxes in MiB, unless it is too old or there is none.
func (s *Service) FreeDisk(ctx context.Context) (mib int64, known bool, err error) {
	mib, err = s.db.Get[int64](ctx, "SELECT free_mib FROM disk_readings WHERE backend=@backend AND read_at>now()-@age*interval '1 second'",
		cask.Args{"backend": s.backend, "age": 3 * s.c.Disk.Interval.Seconds()})
	if errors.Is(err, cask.ErrNotFound) {
		return 0, false, nil
	}
	return mib, err == nil, err
}
