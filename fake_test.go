package atoll

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/isle"
	"github.com/luminyra/ward/authz"
)

// people is an Identity of made-up tokens. A token without the role builder
// is known and may not create.
type people map[string]person

type person struct {
	Caller
	builder bool
}

func (p people) Verify(_ context.Context, token string) (Caller, error) {
	if token == "offline" {
		return Caller{}, authz.ErrUnavailable
	}
	c, ok := p[token]
	if !ok {
		return Caller{}, ErrUnauthenticated
	}
	return c.Caller, nil
}

func (p people) Builder(_ context.Context, token string) (Caller, error) {
	if !p[token].builder {
		return Caller{}, ErrDenied
	}
	return p[token].Caller, nil
}

// The cast: alice and her agent share an organization with bob; carol is in
// another one of the same app; dave has none; mallory has the same IDs as
// alice in another app; retired lost the role.
func cast() people {
	return people{
		"alice":   {Caller{App: "app", Org: "org", ID: "alice"}, true},
		"agent":   {Caller{App: "app", Org: "org", ID: "machine_agent"}, true},
		"bob":     {Caller{App: "app", Org: "org", ID: "bob"}, true},
		"carol":   {Caller{App: "app", Org: "org2", ID: "carol"}, true},
		"dave":    {Caller{App: "app", ID: "dave"}, true},
		"mallory": {Caller{App: "app2", Org: "org", ID: "alice"}, true},
		"moved":   {Caller{App: "app", Org: "org2", ID: "alice"}, true},
		"retired": {Caller{App: "app", Org: "org", ID: "alice"}, false},
	}
}

// fakeCommand is a command of a fake sandbox; end finishes it.
type fakeCommand struct {
	isle.Command
	status isle.CommandStatus
	output []byte
}

type fakeSandbox struct {
	isle.Instance
	spec     isle.Spec
	expires  time.Time
	commands map[string]*fakeCommand
	files    map[string][]byte
	links    map[string]string
}

// fake is a backend in memory. Its fields, set under change, make it fail.
type fake struct {
	mu        sync.Mutex
	n         int
	sandboxes map[string]*fakeSandbox
	created   int
	started   int
	version   string
	// lose makes Create, or Start, act and then fail to answer.
	loseCreate, loseStart bool
	createErr, startErr   error
	deleteErr, findErr    error
	egressErr, agentErr   error
	// during runs in a call, by its name, before it acts.
	during func(call string)
	// shell, if set, runs every command at once and returns its output.
	shell func(id, line string) string
	// program is what listens on every port.
	program *url.URL
	portErr error
	spares  []isle.Spare
}

// Warm implements isle.Warmer: it notes what is wanted.
func (f *fake) Warm(_ context.Context, list []isle.Spare) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spares = list
	return nil
}

func newFake() *fake { return &fake{sandboxes: map[string]*fakeSandbox{}, version: "1"} }

func (f *fake) change(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

func (f *fake) call(name string) {
	if f.during != nil {
		f.during(name)
	}
}

func (f *fake) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{Isolation: "container", Background: true, Files: true, Extend: true, Egress: true, Credentials: true}, nil
}

func (f *fake) Version(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version, nil
}

func (f *fake) Create(_ context.Context, s isle.Spec) (isle.Instance, error) {
	f.call("create")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return isle.Instance{}, f.createErr
	}
	f.n++
	f.created++
	x := isle.Instance{ID: fmt.Sprintf("s%d", f.n), Request: s.Request, State: isle.StateRunning}
	f.sandboxes[x.ID] = &fakeSandbox{Instance: x, spec: s, expires: s.Expires, commands: map[string]*fakeCommand{}, files: map[string][]byte{}}
	if f.loseCreate {
		return isle.Instance{}, isle.ErrUnknown
	}
	return x, nil
}

func (f *fake) FindByRequest(_ context.Context, key string) (isle.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return isle.Instance{}, f.findErr
	}
	for _, s := range f.sandboxes {
		if s.Request == key {
			return s.Instance, nil
		}
	}
	return isle.Instance{}, isle.ErrMissing
}

func (f *fake) box(id string) (*fakeSandbox, error) {
	if s, ok := f.sandboxes[id]; ok {
		return s, nil
	}
	return nil, isle.ErrMissing
}

func (f *fake) Get(_ context.Context, id string) (isle.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err != nil {
		return isle.Instance{}, err
	}
	return s.Instance, nil
}

func (f *fake) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.sandboxes, id)
	return nil
}

func (f *fake) CheckEgress(_ context.Context, id string, e isle.Egress) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err != nil {
		return errors.Join(isle.ErrUnenforced, err)
	}
	if got := s.spec.Egress; got == nil || got.Public != e.Public || len(got.Deny) != len(e.Deny) {
		return isle.ErrUnenforced
	}
	return f.egressErr
}

func (f *fake) Extend(_ context.Context, id string, to time.Time) error {
	f.call("extend")
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err == nil {
		s.expires = to
	}
	return err
}

func (f *fake) Start(_ context.Context, id string, c isle.Command) (string, error) {
	f.call("start")
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err != nil {
		return "", err
	}
	if f.startErr != nil {
		return "", f.startErr
	}
	f.n++
	f.started++
	name := fmt.Sprintf("c%d", f.n)
	s.commands[name] = &fakeCommand{Command: c, status: isle.CommandStatus{Running: true, Started: time.Now()}}
	if f.shell != nil {
		s.commands[name].status, s.commands[name].output = isle.CommandStatus{}, []byte(f.shell(id, c.Line))
	}
	if f.loseStart {
		return "", isle.ErrUnknown
	}
	return name, nil
}

// Exec answers what RealPath asks, from links.
func (f *fake) Exec(_ context.Context, id, line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err != nil {
		return "", err
	}
	path, _, _ := strings.Cut(strings.TrimPrefix(line, "p='"), "'")
	if to, ok := s.links[path]; ok {
		if to == "" {
			return "", &isle.CommandError{Exit: leadsNowhere}
		}
		return to, nil
	}
	return path, nil
}

func (f *fake) find(id, command string) (*fakeCommand, error) {
	s, err := f.box(id)
	if err != nil {
		return nil, err
	}
	c, ok := s.commands[command]
	if !ok {
		return nil, isle.ErrMissing
	}
	return c, nil
}

// end finishes every command that runs.
func (f *fake) end(exit int, after time.Duration, output string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sandboxes {
		for _, c := range s.commands {
			if c.status.Running {
				c.output = append(c.output, output...)
				c.status.Running, c.status.Exit, c.status.Finished = false, exit, c.status.Started.Add(after)
			}
		}
	}
}

func (f *fake) Status(_ context.Context, id, command string) (isle.CommandStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id, command)
	if err != nil {
		return isle.CommandStatus{}, err
	}
	return c.status, nil
}

func (f *fake) Output(_ context.Context, id, command string, offset int64, limit int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id, command)
	if err != nil || offset >= int64(len(c.output)) {
		return nil, err
	}
	b := c.output[offset:]
	return bytes.Clone(b[:min(limit, len(b))]), nil
}

func (f *fake) Cancel(_ context.Context, id, command string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id, command)
	if err == nil && c.status.Running {
		c.status.Running, c.status.Exit, c.status.Finished = false, -1, time.Now()
	}
	return err
}

// UploadAtomic models a backend that publishes by replacing one entry under the lock.
func (f *fake) UploadAtomic(ctx context.Context, id, path string, r io.Reader) error {
	return f.Upload(ctx, id, path, r)
}

func (f *fake) Upload(_ context.Context, id, path string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err == nil {
		s.files[path] = b
	}
	return err
}

func (f *fake) Download(_ context.Context, id, path string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err != nil {
		return nil, err
	}
	b, ok := s.files[path]
	if !ok {
		return nil, isle.ErrMissing
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *fake) List(_ context.Context, id, dir string) ([]isle.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err == nil {
		err = f.agentErr
	}
	if err != nil {
		return nil, err
	}
	var list []isle.FileInfo
	for p, b := range s.files {
		if strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/") {
			list = append(list, isle.FileInfo{Path: p, Size: int64(len(b))})
		}
	}
	return list, nil
}

func (f *fake) Remove(_ context.Context, id, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, err := f.box(id)
	if err == nil {
		delete(s.files, path)
	}
	return err
}

func (f *fake) Port(_ context.Context, id string, port int) (isle.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if port == 44772 {
		return isle.Route{}, isle.ErrInvalid
	}
	if _, err := f.box(id); err != nil {
		return isle.Route{}, err
	}
	if f.portErr != nil {
		return isle.Route{}, f.portErr
	}
	return isle.Route{URL: &url.URL{Scheme: "http", Host: f.program.Host, Path: fmt.Sprint("/proxy/", port)}, Header: http.Header{"X-Agent-Token": {"token of " + id}}}, nil
}

var testHosts = []netip.Prefix{netip.MustParsePrefix("11.0.0.1/32")}
