// Package atomicfile publishes streamed uploads with a same-filesystem rename.
package atomicfile

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luminyra/isle"
)

// Uploader is implemented by backends whose Upload already replaces atomically.
// A backend without this extension is staged by the Atoll adapter.
type Uploader interface {
	UploadAtomic(context.Context, string, string, io.Reader) error
}

type execFunc func(context.Context, string, string) (string, error)
type transferFunc func(context.Context, string, string, io.Reader) error

const checkTarget = `
[ ! -L "$dst" ] && { [ ! -e "$dst" ] || [ -f "$dst" ]; } || exit 22
[ ! -e "$dst" ] || [ -w "$dst" ] || exit 13
`

const prepare = checkTarget + `
parent=${dst%/*}; mkdir -p "${parent:-/}" || exit 13
mkdir -m 700 "$stage" || exit 13`

const publish = checkTarget + `
file=$stage/data
[ ! -L "$file" ] && [ -f "$file" ] && [ "$(stat -c %s "$file")" = "$size" ] || exit 74
if [ -f "$dst" ]; then
 owner=$(stat -c '%u:%g' "$dst") && mode=$(stat -c '%a' "$dst") || exit 13
 [ "$(stat -c '%u:%g' "$file")" = "$owner" ] || chown "$owner" "$file" || exit 13
 # Carry ordinary permissions only. Never grant privileges to replacement content.
 chmod "$(printf '%03o' "$((0$mode & 0777))")" "$file" || exit 13
else
 chmod =rw "$file" || exit 13
fi
mv -fT "$file" "$dst" || exit 13
rmdir "$stage" || :`

const discard = `rm -f "$stage/data" && rmdir "$stage"`

// Replace streams into a private sibling directory. Only a complete transfer
// may publish. A lost reply to the rename leaves the result indeterminate.
func Replace(ctx context.Context, id, dst string, src io.Reader, exec execFunc, transfer transferFunc) error {
	if !isle.ValidPath(dst) || dst == "/" || src == nil {
		return isle.ErrInvalid
	}
	stage := path.Join(path.Dir(dst), ".atoll-upload-"+rand.Text())
	if !isle.ValidPath(stage + "/data") {
		return isle.ErrInvalid
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	prefix := "PATH=/usr/bin:/bin; export PATH; dst=" + quote(dst) + "; stage=" + quote(stage) + "; "
	run := func(ctx context.Context, script string) error {
		_, err := exec(ctx, id, prefix+script)
		if ce, ok := errors.AsType[*isle.CommandError](err); ok {
			switch ce.Exit {
			case 13:
				return isle.ErrDenied
			case 22:
				return isle.ErrInvalid
			default:
				return fmt.Errorf("%w: upload helper exit %d", isle.ErrUnknown, ce.Exit)
			}
		}
		return err
	}
	cleanup := func(script string) {
		// The caller may have disconnected. Cleanup is bounded and only touches this stage.
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = run(c, script)
	}
	if err := run(ctx, prepare); err != nil {
		if !errors.Is(err, isle.ErrInvalid) && !errors.Is(err, isle.ErrDenied) && !errors.Is(err, isle.ErrMissing) {
			// mkdir may have succeeded before its reply was lost. No transfer was issued.
			cleanup("rmdir \"$stage\"")
		}
		return err
	}
	r := &body{src: src}
	err := transfer(ctx, id, stage+"/data", r)
	if err == nil && !r.eof.Load() {
		err = fmt.Errorf("%w: transfer ended before the upload body", isle.ErrUnknown)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = run(ctx, "size="+strconv.FormatInt(r.size.Load(), 10)+"; "+publish)
	}
	if err != nil {
		// Cancellation must not prevent cleanup. Never remove or roll back dst,
		// including when the response to a successful rename has been lost.
		cleanup(discard)
	}
	return err
}

type body struct {
	src  io.Reader
	size atomic.Int64
	eof  atomic.Bool
	err  error // Only the transport reader accesses err.
}

func (r *body) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.src.Read(p)
	r.err = err
	r.size.Add(int64(n))
	if err == io.EOF {
		r.eof.Store(true)
	}
	return n, err
}
