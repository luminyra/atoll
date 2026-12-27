package atoll

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Order asks for a sandbox.
type Order struct {
	Template string `json:"template"`
	// TTLSeconds is how long the sandbox lives; zero takes the template's
	// default.
	TTLSeconds int64 `json:"ttl_seconds,omitzero"`
	// Env is the environment of the sandbox. It is no place for secrets:
	// it is stored until the sandbox starts, and whoever runs the backend
	// can read it.
	Env map[string]string `json:"env,omitzero"`
}

// Limits of what a caller sends as an environment.
const (
	maxEnv      = 64
	maxEnvBytes = 32 << 10
)

// validEnv refuses, besides what cannot be a variable, the names that
// OpenSandbox takes for itself: it hands some to the container that enforces
// the network policy.
func validEnv(env map[string]string) error {
	size := 0
	for k, v := range env {
		size += len(k) + len(v)
		u := strings.ToUpper(k)
		if !isle.ValidEnv(k, v) {
			return refuse(isle.ErrInvalid, "invalid environment variable")
		}
		if strings.HasPrefix(u, "OPENSANDBOX") || strings.HasPrefix(u, "OPEN_SANDBOX") || strings.HasPrefix(u, "EXECD") {
			return refuse(isle.ErrInvalid, "names starting with OPENSANDBOX and EXECD are reserved")
		}
	}
	if len(env) > maxEnv || size > maxEnvBytes {
		return refuse(isle.ErrInvalid, "too many or too large environment variables")
	}
	return nil
}

func validKey(key string) error {
	if key == "" || len(key) > 128 {
		return refuse(isle.ErrInvalid, "an Idempotency-Key of 1 to 128 bytes is required")
	}
	return nil
}

// Apply admits a lease of a template for the caller of token, or returns
// the lease that an earlier Apply with the same idempotency key admitted;
// ErrConflict when that one asked for something else or was archived from
// v0.1.0, which kept no request fingerprint. It returns ErrDenied
// for a template the caller may not use and for a caller whom Ward deleted, ErrQuota when the caller's tenant or
// the machine is at its limit, ErrClosed while the backend is not known to be
// safe, and ErrBackend when another controller has taken over.
func (s *Service) Apply(ctx context.Context, token, key string, o Order) (Lease, error) {
	l, err := s.cmd().apply.Handle(ctx, applyLease{Token: token, Key: key, Order: o})
	if err == nil && l.State == "queued" {
		s.enqueue(l.ID)
	}
	return l, err
}

// applyLease is the input of Apply. Key is the caller's idempotency key.
type applyLease struct {
	Token, Key string
	Order
}

func (in applyLease) bearer() string { return in.Token }

func (in applyLease) Validate() error {
	if err := validKey(in.Key); err != nil {
		return err
	}
	if in.Template == "" || len(in.Template) > 128 || in.TTLSeconds < 0 {
		return refuse(isle.ErrInvalid, "a template is required")
	}
	return validEnv(in.Env)
}

// apply runs in a transaction that locks the controller binding, so that
// admissions happen one after another: neither a takeover nor a concurrent
// Apply can admit a lease past a limit.
type apply struct{ s *Service }

func (h apply) Handle(ctx context.Context, in applyLease) (Lease, error) {
	s, c := h.s, callerOf(ctx)
	body, err := json.Marshal(in.Order, json.Deterministic(true))
	if err != nil {
		return Lease{}, isle.ErrInvalid
	}
	hash := digest(in.Key, string(body))
	// Asks the provider, so before the transaction. A replay does not care.
	why, closed := s.closed(ctx)
	var out lease
	var reason string
	err = s.db.Tx(ctx, func(ctx context.Context) error {
		backend, err := s.db.Get[string](ctx, "SELECT backend FROM controller_binding WHERE singleton FOR UPDATE")
		if err != nil {
			return err
		}
		if backend != s.backend {
			return ErrBackend
		}
		// Ward may still have said yes a moment before it deleted them.
		if gone, err := s.deleted(ctx, c); err != nil {
			return err
		} else if gone {
			return refuse(ErrDenied, "your account was deleted")
		}
		out, err = s.db.Get[lease](ctx, "SELECT "+columns+" FROM leases WHERE tenant=@tenant AND actor=@actor AND request=@request",
			cask.Args{"tenant": c.tenant(), "actor": c.ID, "request": in.Key})
		if err == nil {
			if out.Backend != s.backend {
				return ErrStale
			}
			if out.InputHash != hash {
				return refuse(ErrConflict, "the Idempotency-Key was used for another request")
			}
			return nil
		}
		if !errors.Is(err, cask.ErrNotFound) {
			return err
		}
		if closed != nil {
			reason = why
			return closed
		}
		v, err := s.db.Get[version](ctx, "SELECT "+versionColumns+` FROM templates t JOIN template_versions v ON v.template=t.name AND v.version=t.current
 WHERE t.name=@template AND NOT t.disabled AND v.revoked_at IS NULL AND `+offered+" FOR SHARE OF t",
			cask.Args{"template": in.Template, "app": c.App, "org": c.Org})
		if errors.Is(err, cask.ErrNotFound) {
			return refuse(ErrDenied, "no such template for you")
		}
		if err != nil {
			return err
		}
		if err := s.admitsCredentials(ctx, v.Credentials.V); err != nil {
			if errors.Is(err, ErrClosed) {
				reason = "unverified"
			}
			return err
		}
		ttl := in.TTLSeconds
		if ttl == 0 {
			ttl = v.DefaultTTL
		}
		if ttl > v.MaxTTL {
			return refuse(isle.ErrInvalid, fmt.Sprintf("the template allows at most %s", time.Duration(v.MaxTTL)*time.Second))
		}
		if reason, err = s.fits(ctx, c.tenant(), v); err != nil {
			return err
		}
		out, err = s.db.Get[lease](ctx, `INSERT INTO leases(id,tenant,actor,request,input_hash,template,version,cpu,memory_mib,disk_mib,env,desired,actual,expires,max_expires,backend)
 VALUES(@id,@tenant,@actor,@request,@hash,@template,@version,@cpu,@memory,@disk,@env,'running','queued',now()+@ttl*interval '1 second',now()+@max*interval '1 second',@backend) RETURNING `+columns,
			cask.Args{
				"id": uuid.NewV7().String(), "tenant": c.tenant(), "actor": c.ID, "request": in.Key, "hash": hash,
				"template": v.Template, "version": v.Version, "cpu": v.CPU, "memory": v.MemoryMiB, "disk": v.DiskMiB,
				"env": cask.JSON[map[string]string]{V: in.Env}, "ttl": ttl, "max": v.MaxTTL, "backend": s.backend,
			})
		var cause interface{ SQLState() string }
		if errors.As(err, &cause) && cause.SQLState() == "AT010" {
			return refuse(ErrConflict, "the Idempotency-Key belongs to an archived lease")
		}
		return err
	})
	if reason != "" {
		s.c.refused(reason)
	}
	if err != nil {
		return Lease{}, err
	}
	return out.public(), nil
}

// usage is what the active leases of a tenant, or of all, take.
type usage struct {
	Leases, CPU, Memory int
}

// fits returns ErrQuota, and whose limit it is, when a sandbox of v does not
// fit into the tenant's quota or the machine. A lease counts until the
// provider confirmed that its sandbox is gone.
func (s *Service) fits(ctx context.Context, tenant string, v version) (string, error) {
	sum := "SELECT count(*) AS leases, coalesce(sum(cpu),0) AS cpu, coalesce(sum(memory_mib),0) AS memory FROM leases WHERE actual<>'gone'"
	all, err := s.db.Get[usage](ctx, sum)
	if err != nil {
		return "", err
	}
	own, err := s.db.Get[usage](ctx, sum+" AND tenant=@tenant", cask.Args{"tenant": tenant})
	if err != nil {
		return "", err
	}
	limit := usage{s.c.Limits.Leases, s.c.Limits.CPU, s.c.Limits.MemoryMiB}
	set, err := s.db.Get[usage](ctx, "SELECT leases, cpu, memory_mib AS memory FROM quotas WHERE tenant=@tenant", cask.Args{"tenant": tenant})
	if err == nil {
		limit = set
	} else if !errors.Is(err, cask.ErrNotFound) {
		return "", err
	}
	if what := own.over(limit, v); what != "" {
		return "tenant", refuse(ErrQuota, "your sandboxes are at the limit of "+what)
	}
	if what := all.over(usage{s.c.Limits.TotalLeases, s.c.Limits.TotalCPU, s.c.Limits.TotalMemoryMiB}, v); what != "" {
		return "capacity", refuse(ErrQuota, "the service has no capacity left; try again later")
	}
	return "", nil
}

func (u usage) over(limit usage, v version) string {
	switch {
	case u.Leases+1 > limit.Leases:
		return fmt.Sprintf("%d at once", limit.Leases)
	case u.CPU+v.CPU > limit.CPU:
		return fmt.Sprintf("%d CPUs", limit.CPU)
	case u.Memory+v.MemoryMiB > limit.Memory:
		return fmt.Sprintf("%d MiB of memory", limit.Memory)
	}
	return ""
}
