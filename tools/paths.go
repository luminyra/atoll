package tools

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/luminyra/keel"

	atoll "github.com/luminyra/atoll/sdk"
)

// scopeTimeout bounds how long the scope of a call may take: rules are
// checked before the call runs, and without its context.
const scopeTimeout = 15 * time.Second

// pinKey is the key in keel.State of where a path led when the rules for a
// call were checked.
type pinKey struct{ call, sandbox, path string }

// locate returns where a path of the sandbox leads.
func (o Options) locate(ctx context.Context, tool, p string) (string, error) {
	real, err := o.Sandbox.RealPath(ctx, p)
	if errors.Is(err, atoll.ErrNotFound) {
		return "", fmt.Errorf("%s leads through a link to nowhere", p)
	}
	return real, o.hide(ctx, tool, err)
}

// scope returns what rules must allow for a file: the path as given, and where
// it leads if that is elsewhere. Otherwise a link in a repository, notes for
// .env, would get around a rule that denies the latter. The call then uses the
// file found here and no other.
func (o Options) scope(call *keel.Call, tool, p string) (keel.Scope, error) {
	ctx, stop := context.WithTimeout(context.Background(), scopeTimeout)
	defer stop()
	p = resolve(call, p)
	real, err := o.locate(ctx, tool, p)
	if err != nil {
		return keel.Scope{}, err
	}
	if call.State != nil {
		call.State.Store(pinKey{call.ID, o.Sandbox.ID(), p}, real)
	}
	sc := keel.Scope{Paths: []string{p}}
	if real == p {
		return sc, nil
	}
	// Rules name files beneath the working directory as they are reached
	// from there, also when that itself is a link. Those that forbid may name
	// the real path as well.
	named := real
	if dir := path.Join("/", call.Dir); dir != "/" {
		at, err := o.locate(ctx, tool, dir)
		if err != nil {
			return keel.Scope{}, err
		}
		if rest, ok := strings.CutPrefix(real, strings.TrimSuffix(at, "/")+"/"); ok {
			named = path.Join(dir, rest)
		}
	}
	if named != p {
		sc.Paths = append(sc.Paths, named)
	}
	if named != real {
		sc.Aliases = []string{real}
	}
	return sc, nil
}

// file returns the path of a call by its name and where it led when the
// rules were checked, or leads now if they were not.
func (o Options) file(ctx context.Context, call *keel.Call, tool, p string) (name, real string, err error) {
	name = resolve(call, p)
	if call.State != nil {
		if at, ok := call.State.Load(pinKey{call.ID, o.Sandbox.ID(), name}); ok {
			return name, at.(string), nil
		}
	}
	real, err = o.locate(ctx, tool, name)
	return name, real, err
}
