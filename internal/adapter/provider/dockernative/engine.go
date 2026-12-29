package dockernative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/isle"
	"github.com/luminyra/trans"
)

// Docker Engine API 1.44 is available from Docker 25 onward.
const api = "/v1.44"

// engine asks the Docker Engine through its socket.
type engine struct{ http *http.Client }

func newEngine(socket string) engine {
	return engine{&http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", socket)
			},
			MaxIdleConnsPerHost: 16, IdleConnTimeout: time.Minute,
		}}}
}

// refusal is an answer of the Docker Engine other than 2xx and 304.
type refusal struct {
	status  int
	message string
}

func (r *refusal) Error() string {
	return "docker: " + r.message + " (" + strconv.Itoa(r.status) + ")"
}

func (r *refusal) Unwrap() error {
	switch {
	case r.status == http.StatusNotFound:
		return isle.ErrMissing
	case r.status == http.StatusForbidden || r.status == http.StatusUnauthorized:
		return isle.ErrDenied
	case r.status == http.StatusBadRequest:
		return isle.ErrInvalid
	}
	return isle.ErrUnknown
}

const maxAnswer = 32 << 20

func (e engine) send(ctx context.Context, method, path string, q url.Values, kind string, body io.Reader) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://docker"+api+path+"?"+q.Encode(), body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", isle.ErrInvalid, err)
	}
	if body != nil {
		r.Header.Set("Content-Type", kind)
	}
	res, err := e.http.Do(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", isle.ErrUnknown, err)
	}
	if res.StatusCode/100 == 2 || res.StatusCode == http.StatusNotModified {
		return res, nil
	}
	defer res.Body.Close()
	var m struct{ Message string }
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	if json.Unmarshal(b, &m) != nil {
		m.Message = string(b)
	}
	return nil, &refusal{res.StatusCode, m.Message}
}

// call sends in as JSON and reads the answer into out, unless they are nil.
func (e engine) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("%w: %w", isle.ErrInvalid, err)
		}
		body = bytes.NewReader(b)
	}
	res, err := e.send(ctx, method, path, q, "application/json", body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxAnswer))
		return nil
	}
	if err := (trans.JSONBody{MaxBytes: maxAnswer}).Decode(res.Body, out); err != nil {
		return fmt.Errorf("%w: docker: %w", isle.ErrUnknown, err)
	}
	return nil
}

// pull fetches the missing image through the Engine.
func (e engine) pull(ctx context.Context, image string) error {
	q := url.Values{"fromImage": {image}}
	if at := image[strings.LastIndex(image, "/")+1:]; !strings.ContainsAny(at, ":@") {
		// Without a tag Docker fetches them all.
		q.Set("tag", "latest")
	}
	res, err := e.send(ctx, http.MethodPost, "/images/create", q, "", nil)
	if errors.Is(err, isle.ErrMissing) {
		return fmt.Errorf("%w: %w", isle.ErrInvalid, errors.New(err.Error()))
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	// The answer is the progress, and an error is a line of it.
	for dec := json.NewDecoder(res.Body); ; {
		var line struct{ Error string }
		if err := dec.Decode(&line); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("%w: pull %s: %w", isle.ErrUnknown, image, err)
		}
		if line.Error != "" {
			return fmt.Errorf("%w: pull %s: %s", isle.ErrUnknown, image, line.Error)
		}
	}
}
