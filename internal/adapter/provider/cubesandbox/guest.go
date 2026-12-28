package cubesandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/guestcmd"
	"github.com/luminyra/isle"
)

// Both envd RPCs and /files must use the same unprivileged account. Omitting
// either Basic auth or the file username would select envd's root default.
const guestUser = "nobody"
const connectJSON = "application/connect+json"
const maxGuestFrame = 1 << 20

type requestBuilder func(context.Context, string, string, string, url.Values, io.Reader) (*http.Request, error)

type guestOps struct {
	*guestcmd.Commands
	http         *http.Client
	guestRequest requestBuilder
}

func newGuestOps(client *http.Client, request requestBuilder, cap int64) *guestOps {
	g := &guestOps{http: client, guestRequest: request}
	g.Commands = guestcmd.New(g.runGuest, g.startGuest, cap)
	return g
}

func (p *guestOps) runGuest(ctx context.Context, id string, argv []string, limit int) ([]byte, []byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return p.process(ctx, id, argv, limit, false)
}
func (p *guestOps) startGuest(ctx context.Context, id string, argv []string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _, _, err := p.process(ctx, id, argv, 0, true)
	return err
}

func connectFrame(b []byte) []byte {
	f := make([]byte, 5, len(b)+5)
	binary.BigEndian.PutUint32(f[1:], uint32(len(b)))
	return append(f, b...)
}
func nextFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxGuestFrame {
		return 0, nil, isle.ErrTooLarge
	}
	if h[0] != 0 && h[0] != 2 {
		return 0, nil, isle.ErrUnknown
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return h[0], b, err
}

// The envd specification separates process.exit from the Connect trailer. A
// foreground call requires both. Closing a Start subscription after process.start
// leaves the guest supervisor running, with no request deadline on the process.
func (p *guestOps) process(ctx context.Context, id string, argv []string, limit int, detach bool) ([]byte, []byte, int, error) {
	if limit < 0 || len(argv) == 0 || argv[0] == "" {
		return nil, nil, -1, isle.ErrInvalid
	}
	payload, err := json.Marshal(map[string]any{"stdin": false, "process": map[string]any{"cmd": argv[0], "args": argv[1:], "cwd": "/"}})
	if err != nil {
		return nil, nil, -1, err
	}
	req, err := p.guestRequest(ctx, id, http.MethodPost, "/process.Process/Start", nil, bytes.NewReader(connectFrame(payload)))
	if err != nil {
		return nil, nil, -1, err
	}
	req.SetBasicAuth(guestUser, "")
	req.Header.Set("Content-Type", connectJSON)
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Connect-Accept-Encoding", "identity")
	if !detach {
		req.Header.Set("Connect-Timeout-Ms", "20000")
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, nil, -1, guestTransportError(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, -1, guestHTTPError(resp.StatusCode)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != connectJSON {
		return nil, nil, -1, isle.ErrUnknown
	}
	return readGuestProcess(resp.Body, limit, detach)
}

func readGuestProcess(r io.Reader, limit int, detach bool) ([]byte, []byte, int, error) {
	var out, diag bytes.Buffer
	started, ended := false, false
	exit := -1
	for {
		flags, b, err := nextFrame(r)
		if err != nil {
			return nil, nil, -1, errors.Join(isle.ErrUnknown, err)
		}
		if flags == 2 {
			var trailer struct{ Error json.RawMessage }
			if json.Unmarshal(b, &trailer) != nil || len(trailer.Error) != 0 || !ended {
				return nil, nil, -1, isle.ErrUnknown
			}
			return out.Bytes(), diag.Bytes(), exit, nil
		}
		var m struct {
			Event *struct {
				Start *struct{ PID uint32 }
				Data  *struct{ Stdout, Stderr []byte }
				End   *struct {
					ExitCode int
					Exited   bool
					Error    string
				}
				KeepAlive *struct{}
			}
		}
		if ended || json.Unmarshal(b, &m) != nil || m.Event == nil {
			return nil, nil, -1, isle.ErrUnknown
		}
		e := m.Event
		switch {
		case e.Start != nil:
			if started || e.Start.PID == 0 {
				return nil, nil, -1, isle.ErrUnknown
			}
			started = true
			if detach {
				return nil, nil, 0, nil
			}
		case e.Data != nil:
			if !started {
				return nil, nil, -1, isle.ErrUnknown
			}
			if len(e.Data.Stdout)+len(e.Data.Stderr) > limit-out.Len()-diag.Len() {
				return nil, nil, -1, isle.ErrTooLarge
			}
			out.Write(e.Data.Stdout)
			diag.Write(e.Data.Stderr)
		case e.End != nil:
			if !started || !e.End.Exited || (e.End.Error != "" && e.End.ExitCode == 0) {
				return nil, nil, -1, isle.ErrUnknown
			}
			ended = true
			exit = e.End.ExitCode
		case e.KeepAlive != nil:
		default:
			return nil, nil, -1, isle.ErrUnknown
		}
	}
}

// Do not include URLs, response bodies or access tokens in transport errors.
func guestTransportError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return isle.ErrUnknown
}
func guestHTTPError(status int) error {
	switch status {
	case 401, 403:
		return isle.ErrDenied
	case 404:
		return isle.ErrMissing
	case 400, 422:
		return isle.ErrInvalid
	case 413:
		return isle.ErrTooLarge
	}
	return fmt.Errorf("%w: envd returned HTTP %d", isle.ErrUnknown, status)
}
