package dockernative

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/atomicfile"
	"github.com/luminyra/isle"
)

var _ isle.Files = (*Provider)(nil)

// File helpers run as the workload user. Docker's archive API would access the
// filesystem as the daemon. Paths are always separate argv entries.
const fileShell = `PATH=/usr/bin:/bin; export PATH; `
const (
	writeFile = `
p=$1; d=${p%/*}; mkdir -p "${d:-/}" || exit 13
[ ! -L "$p" ] && { [ ! -e "$p" ] || [ -f "$p" ]; } || exit 22
(exec 3>"$p" && printf '+' && exec cat >&3) || exit 13`
	readFile = `
p=$1; [ ! -L "$p" ] || exit 22; [ -e "$p" ] || exit 2; [ -f "$p" ] || exit 22
(exec 3<"$p" && printf '+' && exec cat <&3) || exit 13`
	removeFile = `
p=$1; [ -e "$p" ] || [ -L "$p" ] || exit 2
[ -L "$p" ] || [ ! -d "$p" ] || exit 22; rm "$p" || exit 13`
	listFiles = `
d=$1; [ -e "$d" ] || exit 2; [ -d "$d" ] || exit 22
[ -r "$d" ] && cd "$d" || exit 13
set -- ./* ./.[!.]* ./..?*
# At most two unmatched patterns can accompany a nonempty directory.
[ "$#" -le 5002 ] || exit 75
n=0; for f do
 [ -e "$f" ] || [ -L "$f" ] || continue
 n=$((n+1)); [ "$n" -le 5000 ] || exit 75
 printf '%s\0' "${f#./}" && stat -c '%f %s %Y' "$f" || exit 13
done`
)

func fileArgs(script, name string) []string {
	return []string{"/bin/sh", "-c", fileShell + script, "file", name}
}

func fileExit(code int) error {
	switch code {
	case 0:
		return nil
	case 2:
		return isle.ErrMissing
	case 13:
		return isle.ErrDenied
	case 22:
		return isle.ErrInvalid
	case 75:
		return isle.ErrTooLarge
	default:
		return fmt.Errorf("%w: file helper exited with code %d", isle.ErrUnknown, code)
	}
}

// fileStream attaches to one non-TTY exec without buffering the file or
// extracting a tar archive. The half-close tells cat when an upload ends.
type fileStream struct {
	*io.PipeReader
	socket *net.UnixConn
	cancel context.CancelFunc
}

func (s *fileStream) Close() error { s.cancel(); return s.PipeReader.Close() }

func (p *Provider) fileStream(ctx context.Context, id, name, script string, stdin bool) (*fileStream, error) {
	if !isle.ValidPath(name) || name == "/" {
		return nil, isle.ErrInvalid
	}
	execID, err := p.createExec(ctx, id, fileArgs(script, name), stdin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var dial net.Dialer
	sock, err := dial.DialContext(ctx, "unix", p.c.Socket)
	if err != nil {
		cancel()
		return nil, errors.Join(isle.ErrUnknown, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = sock.Close() })
	cleanup := func() { stop(); _ = sock.Close(); cancel() }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+api+"/exec/"+execID+"/start", strings.NewReader(`{"Detach":false,"Tty":false}`))
	if err != nil {
		cleanup()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err = req.Write(sock); err != nil {
		cause := ctx.Err()
		cleanup()
		return nil, errors.Join(isle.ErrUnknown, err, cause)
	}
	br := bufio.NewReader(sock)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		cause := ctx.Err()
		cleanup()
		return nil, errors.Join(isle.ErrUnknown, err, cause)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		cleanup()
		_ = resp.Body.Close()
		return nil, isle.StatusError(resp.StatusCode)
	}
	reader, writer := io.Pipe()
	// Cancellation must also unblock a writer waiting for the caller to read.
	stopOutput := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
	stream := &fileStream{reader, sock.(*net.UnixConn), cancel}
	go func() {
		defer cleanup()
		defer stopOutput()
		err := copyExecOutput(br, writer, io.Discard)
		if err == nil {
			var exit int
			exit, err = p.execExit(ctx, execID)
			if err == nil {
				err = fileExit(exit)
			}
		} else {
			err = errors.Join(isle.ErrUnknown, err, ctx.Err())
		}
		_ = writer.CloseWithError(err)
	}()
	// Acknowledge an opened file before returning success or sending its body.
	var marker [1]byte
	if _, err = io.ReadFull(reader, marker[:]); err != nil || marker[0] != '+' {
		_ = stream.Close()
		if err == nil || errors.Is(err, io.EOF) {
			err = isle.ErrUnknown
		}
		return nil, err
	}
	return stream, nil
}

func (p *Provider) Upload(ctx context.Context, id, name string, r io.Reader) error {
	return p.UploadAtomic(ctx, id, name, r)
}

func (p *Provider) UploadAtomic(ctx context.Context, id, name string, r io.Reader) error {
	return atomicfile.Replace(ctx, id, name, r, p.Exec, p.uploadStaged)
}

func (p *Provider) uploadStaged(ctx context.Context, id, name string, r io.Reader) error {
	if r == nil {
		return isle.ErrInvalid
	}
	s, err := p.fileStream(ctx, id, name, writeFile, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if _, err = io.Copy(s.socket, r); err != nil {
		return errors.Join(err, ctx.Err())
	}
	if err = s.socket.CloseWrite(); err != nil {
		return errors.Join(err, ctx.Err())
	}
	_, err = io.Copy(io.Discard, s)
	return err
}
func (p *Provider) Download(ctx context.Context, id, name string) (io.ReadCloser, error) {
	s, err := p.fileStream(ctx, id, name, readFile, false)
	if err != nil {
		return nil, err
	}
	return s, nil
}
func (p *Provider) List(ctx context.Context, id, dir string) ([]isle.FileInfo, error) {
	if !isle.ValidPath(dir) {
		return nil, isle.ErrInvalid
	}
	out, _, code, err := p.run(ctx, id, fileArgs(listFiles, dir), 1<<20)
	if err != nil {
		return nil, err
	}
	if err = fileExit(code); err != nil {
		return nil, err
	}
	return parseFiles(dir, out)
}
func parseFiles(dir string, b []byte) ([]isle.FileInfo, error) {
	files := []isle.FileInfo{}
	for len(b) > 0 {
		if len(files) >= 5000 {
			return nil, isle.ErrTooLarge
		}
		name, rest, ok := bytes.Cut(b, []byte{0})
		if !ok || len(name) == 0 || bytes.ContainsRune(name, '/') || string(name) == "." || string(name) == ".." {
			return nil, isle.ErrUnknown
		}
		line, rest, ok := bytes.Cut(rest, []byte{'\n'})
		f := strings.Fields(string(line))
		if !ok || len(f) != 3 {
			return nil, isle.ErrUnknown
		}
		mode, e1 := strconv.ParseUint(f[0], 16, 32)
		size, e2 := strconv.ParseInt(f[1], 10, 64)
		mtime, e3 := strconv.ParseInt(f[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || size < 0 {
			return nil, isle.ErrUnknown
		}
		files = append(files, isle.FileInfo{Path: path.Join(dir, string(name)), Dir: mode&0170000 == 0040000, Size: size, Modified: time.Unix(mtime, 0).UTC()})
		b = rest
	}
	slices.SortFunc(files, func(a, b isle.FileInfo) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}
func (p *Provider) Remove(ctx context.Context, id, name string) error {
	if !isle.ValidPath(name) || name == "/" {
		return isle.ErrInvalid
	}
	_, _, code, err := p.run(ctx, id, fileArgs(removeFile, name), 4096)
	if err != nil {
		return err
	}
	return fileExit(code)
}
