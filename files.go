package atoll

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/luminyra/isle"
)

// File is a file or directory of a sandbox.
type File struct {
	Path     string    `json:"path"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified_at"`
}

func validPath(p string) error {
	if !isle.ValidPath(p) {
		return refuse(isle.ErrInvalid, "a path must be absolute and clean")
	}
	return nil
}

// Upload writes a file of the caller's sandbox, replacing it and making its
// directories. When r fails or is too long, a part of it may stay.
func (s *Service) Upload(ctx context.Context, token, lease, path string, r io.Reader) error {
	_, err := s.cmd().upload.Handle(ctx, uploadFile{Token: token, Lease: lease, Path: path, Body: r})
	return err
}

// uploadFile is the input of Upload.
type uploadFile struct {
	Token, Lease, Path string
	Body               io.Reader
}

func (in uploadFile) bearer() string  { return in.Token }
func (in uploadFile) Validate() error { return validPath(in.Path) }

type upload struct{ s *Service }

func (h upload) Handle(ctx context.Context, in uploadFile) (struct{}, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	r := &capped{r: in.Body, left: h.s.c.Limits.FileBytes}
	err = h.s.c.Provider.Upload(ctx, l.ExternalID, in.Path, r)
	if r.over {
		err = h.s.tooLarge()
	}
	return struct{}{}, err
}

func (s *Service) tooLarge() error {
	return refuse(isle.ErrInvalid, fmt.Sprintf("a file may have at most %d bytes", s.c.Limits.FileBytes))
}

var errOver = errors.New("atoll: file too large")

// capped fails, rather than ends, once more than left bytes came.
type capped struct {
	r    io.Reader
	left int64
	over bool
}

func (c *capped) Read(p []byte) (int, error) {
	if c.over {
		return 0, errOver
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		n, c.over = int(c.left), true
		err = errOver
	}
	c.left -= int64(n)
	return n, err
}

// Download returns the content of a file of the caller's sandbox, which the
// caller closes. Reading a file over the limit fails at the limit.
func (s *Service) Download(ctx context.Context, token, lease, path string) (io.ReadCloser, error) {
	d, err := s.cmd().download.Handle(ctx, downloadFile{Token: token, Lease: lease, Path: path})
	return d.body, err
}

// downloadFile is the input of Download.
type downloadFile struct{ Token, Lease, Path string }

func (in downloadFile) bearer() string  { return in.Token }
func (in downloadFile) Validate() error { return validPath(in.Path) }

type download struct{ body io.ReadCloser }

type downloads struct{ s *Service }

func (h downloads) Handle(ctx context.Context, in downloadFile) (download, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return download{}, err
	}
	body, err := h.s.c.Provider.Download(ctx, l.ExternalID, in.Path)
	if err != nil {
		return download{}, err
	}
	return download{struct {
		io.Reader
		io.Closer
	}{&capped{r: body, left: h.s.c.Limits.FileBytes}, body}}, nil
}

// Files returns what a directory of the caller's sandbox holds. One of
// thousands of entries is isle.ErrInvalid.
func (s *Service) Files(ctx context.Context, token, lease, dir string) ([]File, error) {
	return s.cmd().files.Handle(ctx, listFiles{Token: token, Lease: lease, Dir: dir})
}

// listFiles is the input of Files.
type listFiles struct{ Token, Lease, Dir string }

func (in listFiles) bearer() string  { return in.Token }
func (in listFiles) Validate() error { return validPath(in.Dir) }

type files struct{ s *Service }

func (h files) Handle(ctx context.Context, in listFiles) ([]File, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return nil, err
	}
	list, err := h.s.c.Provider.List(ctx, l.ExternalID, in.Dir)
	if errors.Is(err, isle.ErrTooLarge) {
		return nil, refuse(isle.ErrInvalid, "the directory holds too much to list; run ls or find in the sandbox")
	}
	out := make([]File, len(list))
	for i, f := range list {
		out[i] = File(f)
	}
	return out, err
}

// Remove deletes a file of the caller's sandbox.
func (s *Service) Remove(ctx context.Context, token, lease, path string) error {
	_, err := s.cmd().remove.Handle(ctx, removeFile{Token: token, Lease: lease, Path: path})
	return err
}

// removeFile is the input of Remove.
type removeFile struct{ Token, Lease, Path string }

func (in removeFile) bearer() string  { return in.Token }
func (in removeFile) Validate() error { return validPath(in.Path) }

type remove struct{ s *Service }

func (h remove) Handle(ctx context.Context, in removeFile) (struct{}, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, h.s.c.Provider.Remove(ctx, l.ExternalID, in.Path)
}
