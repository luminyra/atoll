package sandboxes

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

const versionAge = time.Minute

func (s *Service) backendVersion(ctx context.Context) (string, error) {
	if v, ok := s.version.Get(versionAge); ok {
		return v, nil
	}
	v, err := s.c.Provider.Version(ctx)
	if err != nil {
		return "", fmt.Errorf("atoll: backend version: %w", err)
	}
	s.version.Set(v)
	return v, nil
}

func (s *Service) open(ctx context.Context) error {
	_, err := s.closed(ctx)
	return err
}

func (s *Service) closed(ctx context.Context) (string, error) {
	v, err := s.backendVersion(ctx)
	if err != nil {
		return "backend", err
	}
	contained, disk, err := s.c.Store.LatestVerification(ctx, s.backend, v, s.deniedHash)
	if err != nil {
		return "", err
	}
	if !contained {
		return "unverified", sandbox.Refuse(sandbox.ErrClosed, "an operator must run atoll verify first, and it must pass")
	}
	if !disk && !s.c.Disk.Separate {
		return "unverified", sandbox.Refuse(sandbox.ErrClosed, "an operator must confirm with disk.separate_partition that sandboxes cannot fill the machine's own disk")
	}
	if s.c.Disk.Interval <= 0 {
		return "", nil
	}
	free, known, err := s.queries.FreeDisk(ctx)
	switch {
	case err != nil:
		return "", err
	case !known:
		return "disk", sandbox.Refuse(sandbox.ErrClosed, "the free disk space is not known; try again in a minute")
	case free < s.c.Disk.MinFreeMiB:
		return "disk", sandbox.Refuse(sandbox.ErrClosed, "the disk is nearly full")
	}
	return "", nil
}

func (s *Service) admitsCredentials(ctx context.Context, list []sandbox.Credential) error {
	if len(list) == 0 {
		return nil
	}
	if _, err := s.credentials(list); err != nil {
		slog.ErrorContext(ctx, "atoll cannot make a sandbox with credentials", slog.Any("error", err))
		return sandbox.Refuse(sandbox.ErrClosed, "the template's credentials are not configured; an operator must add them")
	}
	version, err := s.backendVersion(ctx)
	if err != nil {
		return err
	}
	held, err := s.c.Store.LatestCredentialVerification(ctx, s.backend, version, s.deniedHash)
	if err != nil {
		return err
	}
	if !held {
		return sandbox.Refuse(sandbox.ErrClosed, "an operator must run atoll verify first, and find that credentials are safe")
	}
	return nil
}
