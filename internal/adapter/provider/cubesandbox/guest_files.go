package cubesandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/atomicfile"
	"github.com/luminyra/isle"
)

var _ isle.Files = (*guestOps)(nil)

// Stream the file without buffering or retrying a possibly partial write. The
// caller's reader supplies the Atoll file limit. A premature success response
// from a proxy must not be reported as a completed upload.
type uploadReader struct {
	src      io.Reader
	complete atomic.Bool
}

func (r *uploadReader) Read(b []byte) (int, error) {
	n, e := r.src.Read(b)
	if e == io.EOF {
		r.complete.Store(true)
	}
	return n, e
}
func (p *guestOps) Upload(ctx context.Context, id, name string, src io.Reader) error {
	return p.UploadAtomic(ctx, id, name, src)
}

func (p *guestOps) UploadAtomic(ctx context.Context, id, name string, src io.Reader) error {
	return atomicfile.Replace(ctx, id, name, src, p.Exec, p.uploadStaged)
}

func (p *guestOps) uploadStaged(ctx context.Context, id, name string, src io.Reader) error {
	if !isle.ValidPath(name) || name == "/" || src == nil {
		return isle.ErrInvalid
	}
	// Multipart is accepted by both Cube's Rust envd and the default Go envd.
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	if _, err := w.CreateFormFile("file", "upload"); err != nil {
		return err
	}
	pre := form.Len()
	if err := w.Close(); err != nil {
		return err
	}
	r := &uploadReader{src: io.MultiReader(bytes.NewReader(form.Bytes()[:pre]), src, bytes.NewReader(form.Bytes()[pre:]))}
	req, err := p.guestRequest(ctx, id, http.MethodPost, "/files", url.Values{"username": {guestUser}, "path": {name}}, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := p.http.Do(req)
	if err != nil {
		return guestTransportError(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return guestHTTPError(resp.StatusCode)
	}
	if !r.complete.Load() {
		return isle.ErrUnknown
	}
	return nil
}
func (p *guestOps) Download(ctx context.Context, id, name string) (io.ReadCloser, error) {
	if !isle.ValidPath(name) || name == "/" {
		return nil, isle.ErrInvalid
	}
	req, err := p.guestRequest(ctx, id, http.MethodGet, "/files", url.Values{"username": {guestUser}, "path": {name}}, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, guestTransportError(ctx)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, guestHTTPError(resp.StatusCode)
	}
	return resp.Body, nil
}
func (p *guestOps) List(ctx context.Context, id, dir string) ([]isle.FileInfo, error) {
	if !isle.ValidPath(dir) {
		return nil, isle.ErrInvalid
	}
	b, err := json.Marshal(map[string]any{"path": dir, "depth": 1})
	if err != nil {
		return nil, err
	}
	req, err := p.guestRequest(ctx, id, http.MethodPost, "/filesystem.Filesystem/ListDir", nil, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(guestUser, "")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, guestTransportError(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, guestHTTPError(resp.StatusCode)
	}
	return readGuestList(resp.Body, dir)
}
func readGuestList(r io.Reader, dir string) ([]isle.FileInfo, error) {
	const max = 2 << 20
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, isle.ErrUnknown
	}
	if len(b) > max {
		return nil, isle.ErrTooLarge
	}
	var list struct {
		Entries []struct {
			Name, Type, Path string
			Size             json.Number
			ModifiedTime     time.Time
		}
	}
	if json.Unmarshal(b, &list) != nil {
		return nil, isle.ErrUnknown
	}
	if len(list.Entries) > 5000 {
		return nil, isle.ErrTooLarge
	}
	files := make([]isle.FileInfo, 0, len(list.Entries))
	for _, x := range list.Entries {
		if !isle.ValidPath(x.Path) || x.Path == dir || path.Dir(x.Path) != dir || x.Name != path.Base(x.Path) {
			return nil, isle.ErrUnknown
		}
		var size int64
		if x.Size != "" {
			size, err = x.Size.Int64()
			if err != nil || size < 0 {
				return nil, isle.ErrUnknown
			}
		}
		files = append(files, isle.FileInfo{Path: x.Path, Dir: x.Type == "FILE_TYPE_DIRECTORY", Size: size, Modified: x.ModifiedTime})
	}
	slices.SortFunc(files, func(a, b isle.FileInfo) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}
func (p *guestOps) Remove(ctx context.Context, id, name string) error {
	if !isle.ValidPath(name) || name == "/" {
		return isle.ErrInvalid
	}
	// envd Filesystem.Remove recursively deletes directories. A non-recursive
	// unlink under the file identity preserves Atoll's single-file semantics.
	_, _, code, err := p.runGuest(ctx, id, []string{"/bin/sh", "-c", `[ -L "$1" ] || { [ -e "$1" ] || exit 2; [ ! -d "$1" ] || exit 22; }; rm -- "$1"`, "rm", name}, 4096)
	if err != nil {
		return err
	}
	switch code {
	case 0:
		return nil
	case 2:
		return isle.ErrMissing
	case 22:
		return isle.ErrInvalid
	}
	return isle.ErrDenied
}
