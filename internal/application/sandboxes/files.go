package sandboxes

import (
	"context"
	"io"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Upload writes a file of the caller's sandbox, capped at Limits.FileBytes.
func (s *Service) Upload(ctx context.Context, token, lease, path string, r io.Reader) error {
	_, err := s.cmd().upload.Handle(ctx, uploadFile{Token: token, Lease: lease, Path: path, Body: r})
	return err
}

type uploadFile struct {
	Token, Lease, Path string
	Body               io.Reader
}

func (in uploadFile) Bearer() string  { return in.Token }
func (in uploadFile) Validate() error { return sandbox.ValidatePath(in.Path) }

type upload struct{ s *Service }

func (h upload) Handle(ctx context.Context, in uploadFile) (struct{}, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	r := &sandbox.CappedReader{R: in.Body, Left: h.s.c.Limits.FileBytes}
	err = h.s.c.Provider.Upload(ctx, l.ExternalID, in.Path, r)
	if r.Over.Load() {
		err = h.s.c.Limits.TooLargeError()
	}
	return struct{}{}, err
}

// Remove deletes a file of the caller's sandbox.
func (s *Service) Remove(ctx context.Context, token, lease, path string) error {
	_, err := s.cmd().remove.Handle(ctx, removeFile{Token: token, Lease: lease, Path: path})
	return err
}

type removeFile struct{ Token, Lease, Path string }

func (in removeFile) Bearer() string  { return in.Token }
func (in removeFile) Validate() error { return sandbox.ValidatePath(in.Path) }

type remove struct{ s *Service }

func (h remove) Handle(ctx context.Context, in removeFile) (struct{}, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.c.Provider.Remove(ctx, l.ExternalID, in.Path)
}
