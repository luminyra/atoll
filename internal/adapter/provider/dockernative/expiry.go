package dockernative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/isle"
)

// list asks Docker for exact label matches. Callers recheck ownership by ID
// before acting on a result, even if the Docker list changed in the meantime.
func (p *Provider) list(ctx context.Context, request string) ([]string, error) {
	labels := []string{isle.OwnerLabel + "=" + p.c.Owner, roleLabel + "=" + role}
	if request != "" {
		labels = append(labels, isle.RequestLabel+"="+request)
	}
	filters, _ := json.Marshal(map[string][]string{"label": labels})
	var rows []struct{ ID string }
	if err := p.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"true"}, "filters": {string(filters)}}, nil, &rows); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		if !containerID.MatchString(r.ID) {
			return nil, isle.ErrUnknown
		}
		ids = append(ids, r.ID)
	}
	return ids, nil
}

func (p *Provider) FindByRequest(ctx context.Context, request string) (isle.Instance, error) {
	if !isle.ValidID(request) {
		return isle.Instance{}, isle.ErrInvalid
	}
	ids, err := p.list(ctx, request)
	if err != nil {
		return isle.Instance{}, err
	}
	var found isle.Instance
	for _, id := range ids {
		x, err := p.Get(ctx, id)
		if errors.Is(err, isle.ErrMissing) {
			continue
		}
		if err != nil {
			return isle.Instance{}, err
		}
		if x.Request != request {
			continue
		}
		if found.ID != "" {
			return isle.Instance{}, isle.ErrUnknown
		}
		found = x
	}
	if found.ID == "" {
		return found, isle.ErrMissing
	}
	return found, nil
}

func leaseTime(c container) (time.Time, error) {
	prefix := "/atoll-native-" + c.ID + "-"
	s, ok := strings.CutPrefix(c.Name, prefix)
	if !ok {
		return time.Time{}, isle.ErrUnknown
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return time.Time{}, isle.ErrUnknown
	}
	return time.Unix(0, v), nil
}

// Extend renames the current lease. A stale reaper or a concurrent extension
// using the old name then observes a miss; neither can delete a renewed lease.
func (p *Provider) Extend(ctx context.Context, id string, until time.Time) error {
	if !until.After(time.Now()) || until.UnixNano() <= 0 {
		return isle.ErrInvalid
	}
	c, err := p.lookup(ctx, id)
	if err != nil {
		return err
	}
	old, err := leaseTime(c)
	if err != nil {
		return err
	}
	if !old.After(time.Now()) {
		return isle.ErrInvalid
	}
	if !until.After(old) {
		return nil
	}
	if err = p.rename(ctx, strings.TrimPrefix(c.Name, "/"), leaseName(c.ID, until)); errors.Is(err, isle.ErrMissing) {
		// The old name vanished. Distinguish a deleted sandbox from a successful
		// concurrent renewal or an inconclusive race.
		current, readErr := p.lookup(ctx, id)
		if readErr != nil {
			return readErr
		}
		deadline, readErr := leaseTime(current)
		if readErr == nil && !deadline.Before(until) {
			return nil
		}
		return isle.ErrUnknown
	}
	return err
}

// Reap removes expired leases and abandoned creations. The leased name embeds
// the full immutable ID plus the observed expiry, so it cannot hit a replacement
// container or a concurrent renewal. Nothing in the sandbox can rename itself.
func (p *Provider) Reap(ctx context.Context) error {
	ids, err := p.list(ctx, "")
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		c, err := p.lookup(ctx, id)
		if err == nil {
			if c.Name == "/"+p.claimName(c.Config.Labels[isle.RequestLabel]) {
				if time.Since(c.Created) > 2*creationTimeout {
					err = p.remove(ctx, c.ID)
				}
			} else {
				var until time.Time
				until, err = leaseTime(c)
				if err == nil && !time.Now().Before(until) {
					err = p.remove(ctx, strings.TrimPrefix(c.Name, "/"))
				}
			}
		}
		if err != nil && !errors.Is(err, isle.ErrMissing) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
