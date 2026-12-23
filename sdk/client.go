package atoll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"uuid"
)

// Config says how to reach atoll.
type Config struct {
	// URL is atoll's origin, such as https://atoll.internal. A plain http
	// origin sends the token in the clear: use it on loopback or inside a
	// private network only.
	URL string
	// Token returns a Ward access token of the caller. It is called for
	// every request; the Token method of ward/sdk's MachineTokens, which
	// renews a machine's, fits.
	Token func(context.Context) (string, error)
	// HTTP makes the calls. Nil uses a client of its own. Its timeout, if
	// any, must allow for polls of 30 seconds and for files.
	HTTP *http.Client
	// Retry is how long a call is repeated while atoll does not answer:
	// one minute when zero, not at all when negative.
	Retry time.Duration
}

// Client calls atoll. It is safe for concurrent use.
type Client struct {
	base  string
	token func(context.Context) (string, error)
	http  *http.Client
	retry time.Duration
}

// New returns a client.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("atoll: URL must be an http or https origin")
	}
	if cfg.Token == nil {
		return nil, errors.New("atoll: Token is required")
	}
	c := &Client{base: u.Scheme + "://" + u.Host + "/v1", token: cfg.Token, retry: cfg.Retry}
	if c.retry == 0 {
		c.retry = time.Minute
	}
	h := http.Client{}
	if cfg.HTTP != nil {
		h = *cfg.HTTP
	}
	// The token is for atoll alone.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &h
	return c, nil
}

// Error is an answer of atoll that is not a success. Compare it with
// errors.Is and the Err values below.
type Error struct {
	Status int
	// Message says what is wrong, in atoll's words.
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("atoll: %s (%d)", e.Message, e.Status) }

func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Status == e.Status
}

var (
	// ErrInvalid is a malformed request, or one over a fixed limit.
	ErrInvalid = &Error{http.StatusBadRequest, "invalid"}
	// ErrUnauthenticated is a missing, invalid or expired token.
	ErrUnauthenticated = &Error{http.StatusUnauthorized, "not authenticated"}
	// ErrDenied is a refused operation, and a sandbox, command or template
	// that does not exist or is somebody else's.
	ErrDenied = &Error{http.StatusForbidden, "denied"}
	// ErrNotFound is a file that does not exist.
	ErrNotFound = &Error{http.StatusNotFound, "not found"}
	// ErrStale is a sandbox that does not run, not yet or no more, or an
	// idempotency key used for something else.
	ErrStale = &Error{http.StatusConflict, "stale"}
	// ErrLimit is a quota that is used up. Try again when a sandbox, or a
	// command, ended.
	ErrLimit = &Error{http.StatusTooManyRequests, "limit reached"}
	// ErrUnavailable is atoll, its backend or Ward out of order.
	ErrUnavailable = &Error{http.StatusServiceUnavailable, "unavailable"}
)

// maxAnswer bounds the JSON answers.
const maxAnswer = 4 << 20

// answerWithin is how long atoll may take to answer, waits not counted.
const answerWithin = time.Minute

// call sends one JSON request, again while atoll does not answer, and
// decodes the answer into out. wait is how long the request asks atoll to
// wait.
func (c *Client) call(ctx context.Context, method, path, key string, in, out any, wait time.Duration) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("atoll: %w", err)
		}
	}
	deadline := time.Now().Add(c.retry)
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		again, err := c.once(ctx, method, path, key, body, out, wait)
		if err == nil || !again || time.Now().Add(pause).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(pause):
		}
	}
}

// once sends a request and reports whether a failure may pass.
func (c *Client) once(ctx context.Context, method, path, key string, body []byte, out any, wait time.Duration) (again bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, wait+answerWithin)
	defer cancel()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	res, err := c.send(ctx, method, path, key, "application/json", r, -1)
	if err != nil {
		return passing(method, err), err
	}
	defer res.Body.Close()
	if out == nil {
		return false, nil
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(out); err != nil {
		return true, fmt.Errorf("atoll: read the answer: %w", err)
	}
	return false, nil
}

// passing reports whether a failure is one of the way to atoll, or of an
// atoll that restarts. An atoll that says it is unavailable is asked again
// only for what reads: it may refuse a new sandbox like that for hours.
func passing(method string, err error) bool {
	if _, ok := errors.AsType[*tokenError](err); ok {
		return false
	}
	e, ok := errors.AsType[*Error](err)
	if !ok {
		return true
	}
	switch e.Status {
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return true
	case http.StatusServiceUnavailable:
		return method == http.MethodGet
	}
	return false
}

type tokenError struct{ err error }

func (e *tokenError) Error() string { return "atoll: token: " + e.err.Error() }
func (e *tokenError) Unwrap() error { return e.err }

// send returns the response of a success, whose body the caller closes.
func (c *Client) send(ctx context.Context, method, path, key, kind string, body io.Reader, length int64) (*http.Response, error) {
	token, err := c.token(ctx)
	if err != nil {
		return nil, &tokenError{err}
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("atoll: %w", err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		r.Header.Set("Content-Type", kind)
	}
	if length >= 0 {
		r.ContentLength = length
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	res, err := c.http.Do(r)
	if err != nil {
		return nil, fmt.Errorf("atoll: %w", err)
	}
	if res.StatusCode/100 == 2 {
		return res, nil
	}
	defer res.Body.Close()
	e := &Error{Status: res.StatusCode, Message: http.StatusText(res.StatusCode)}
	var p struct{ Detail, Title, Message string }
	if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&p) == nil {
		for _, s := range []string{p.Detail, p.Message, p.Title} {
			if s != "" {
				e.Message = s
				break
			}
		}
	}
	return nil, e
}

func keyOr(key string) string {
	if key == "" {
		return uuid.NewV4().String()
	}
	return key
}
