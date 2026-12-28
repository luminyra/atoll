// Package sandbox contains the pure domain entities, value objects,
// validation rules, and state invariants of atoll. It has no SQL, HTTP,
// provider, or other infrastructure imports.
package sandbox

import (
	"errors"
	"fmt"
)

var (
	// ErrBackend refuses starting or admitting while another backend owns active leases.
	ErrBackend = errors.New("atoll: restore original backend and drain active leases before switching")
	// ErrQuota reports that a tenant or machine limit has been reached.
	ErrQuota = errors.New("atoll: limit reached")
	// ErrStale reports that a lease or session is no longer current.
	ErrStale = errors.New("atoll: lease or session no longer current")
	// ErrConflict is an idempotency key that was used with another request.
	ErrConflict = errors.New("atoll: idempotency key used for another request")
	// ErrClosed refuses new leases while nothing shows that the backend
	// contains its sandboxes, or while its disk is nearly full.
	ErrClosed = errors.New("atoll: no new leases")
	// ErrUnauthenticated is a missing, invalid or expired token.
	ErrUnauthenticated = errors.New("atoll: not authenticated")
	// ErrDenied is a refused operation, and the answer for whatever is not
	// the caller's own, whether or not it exists.
	ErrDenied = errors.New("atoll: denied")
	// ErrInvalid reports a malformed or unacceptable argument or specification.
	ErrInvalid = errors.New("atoll: invalid specification")
	// ErrMissing reports that a requested resource does not exist.
	ErrMissing = errors.New("atoll: resource absent")
	// ErrUnsupported reports a capability or feature that is not available.
	ErrUnsupported = errors.New("atoll: required capability unavailable")
	// ErrUnknown reports an uncertain provider or backend outcome.
	ErrUnknown = errors.New("atoll: provider outcome uncertain")
	// ErrRateLimited reports that the caller exceeded a rate limit.
	ErrRateLimited = errors.New("atoll: rate limited")
	// ErrUnavailable reports that an upstream dependency could not answer.
	ErrUnavailable = errors.New("atoll: unavailable")
	// ErrTooLarge reports a response or directory listing larger than allowed.
	ErrTooLarge = errors.New("atoll: answer too large")
)

// Refusal is an error whose text may be shown to the caller.
type Refusal struct {
	Cause error
	Text  string
}

func (r *Refusal) Error() string { return r.Cause.Error() + ": " + r.Text }
func (r *Refusal) Unwrap() error { return r.Cause }

// Refuse attaches caller-facing text to cause.
func Refuse(cause error, text string) error { return &Refusal{Cause: cause, Text: text} }

// RefusalText extracts caller-facing refusal text from err, if any.
func RefusalText(err error) (string, bool) {
	if r, ok := errors.AsType[*Refusal](err); ok {
		return r.Text, true
	}
	return "", false
}

// IsRefusal reports whether err is a client/caller refusal (4xx) rather than
// an infrastructure or availability failure (5xx).
func IsRefusal(err error) bool {
	return errors.Is(err, ErrUnauthenticated) ||
		errors.Is(err, ErrDenied) ||
		errors.Is(err, ErrQuota) ||
		errors.Is(err, ErrRateLimited) ||
		errors.Is(err, ErrStale) ||
		errors.Is(err, ErrConflict) ||
		errors.Is(err, ErrInvalid) ||
		errors.Is(err, ErrUnsupported) ||
		errors.Is(err, ErrMissing)
}

// CommandError represents an in-sandbox command that exited with a nonzero code.
type CommandError struct {
	Exit           int
	Stdout, Stderr string
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("atoll: command failed with exit code %d", e.Exit)
}
