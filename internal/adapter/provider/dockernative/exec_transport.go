package dockernative

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/luminyra/isle"
)

// createExec uses the same unprivileged identity as the container's workload.
// Only the full ID returned by an ownership and network check reaches Docker.
func (p *Provider) createExec(ctx context.Context, id string, argv []string, stdin bool) (string, error) {
	if len(argv) == 0 || argv[0] == "" {
		return "", isle.ErrInvalid
	}
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return "", isle.ErrInvalid
		}
	}
	c, err := p.owned(ctx, id)
	if err != nil {
		return "", err
	}
	in := struct {
		User                                         string
		Cmd                                          []string
		AttachStdin, AttachStdout, AttachStderr, Tty bool
	}{User: "65534:65534", Cmd: argv, AttachStdin: stdin, AttachStdout: true, AttachStderr: true}
	var out struct{ ID string }
	if err = p.call(ctx, http.MethodPost, "/containers/"+c.ID+"/exec", nil, in, &out); err != nil {
		return "", err
	}
	if !containerID.MatchString(out.ID) {
		return "", isle.ErrUnknown
	}
	return out.ID, nil
}

// copyExecOutput streams Docker's eight-byte frame headers and payloads. A bad
// stream, an incomplete frame or a daemon error can never be an empty success.
func copyExecOutput(r io.Reader, stdout, stderr io.Writer) error {
	var h [8]byte
	// A reusable buffer also bounds memory for a very large announced frame.
	buf := make([]byte, 32<<10)
	limited := &io.LimitedReader{R: r}
	for {
		_, err := io.ReadFull(r, h[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: docker exec header: %w", isle.ErrUnknown, err)
		}
		if h[1] != 0 || h[2] != 0 || h[3] != 0 {
			return fmt.Errorf("%w: invalid Docker exec header", isle.ErrUnknown)
		}
		var w io.Writer
		switch h[0] {
		case 1:
			w = stdout
		case 2:
			w = stderr
		default:
			return fmt.Errorf("%w: Docker exec stream %d", isle.ErrUnknown, h[0])
		}
		limited.N = int64(binary.BigEndian.Uint32(h[4:]))
		if _, err = io.CopyBuffer(w, limited, buf); err != nil {
			return err
		}
		if limited.N != 0 {
			return fmt.Errorf("%w: %w", isle.ErrUnknown, io.ErrUnexpectedEOF)
		}
	}
}

// Docker can close the output stream just before inspect publishes the exit.
func (p *Provider) execExit(ctx context.Context, id string) (int, error) {
	if !containerID.MatchString(id) {
		return -1, isle.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		var info struct {
			Running  *bool
			ExitCode *int
		}
		if err := p.call(ctx, http.MethodGet, "/exec/"+id+"/json", nil, nil, &info); err != nil {
			return -1, err
		}
		if info.Running == nil {
			return -1, isle.ErrUnknown
		}
		if !*info.Running {
			if info.ExitCode == nil {
				return -1, isle.ErrUnknown
			}
			return *info.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, errors.Join(isle.ErrUnknown, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

type execBuffer struct {
	b    bytes.Buffer
	left *int
}

func (w *execBuffer) Write(b []byte) (int, error) {
	if len(b) > *w.left {
		n, _ := w.b.Write(b[:*w.left])
		*w.left = 0
		return n, isle.ErrTooLarge
	}
	*w.left -= len(b)
	return w.b.Write(b)
}

// run attaches to a short-lived helper with a single bounded output budget.
func (p *Provider) run(ctx context.Context, id string, argv []string, limit int) (stdout, stderr []byte, exit int, err error) {
	if limit < 0 {
		return nil, nil, -1, isle.ErrInvalid
	}
	execID, err := p.createExec(ctx, id, argv, false)
	if err != nil {
		return nil, nil, -1, err
	}
	res, err := p.send(ctx, http.MethodPost, "/exec/"+execID+"/start", nil, "application/json", strings.NewReader("{}"))
	if err != nil {
		return nil, nil, -1, err
	}
	defer res.Body.Close()
	out, diagnostic := execBuffer{left: &limit}, execBuffer{left: &limit}
	if err = copyExecOutput(res.Body, &out, &diagnostic); err != nil {
		return out.b.Bytes(), diagnostic.b.Bytes(), -1, err
	}
	exit, err = p.execExit(ctx, execID)
	return out.b.Bytes(), diagnostic.b.Bytes(), exit, err
}
