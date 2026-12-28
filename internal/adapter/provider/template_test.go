package provider

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	osbdocker "github.com/luminyra/isle/opensandbox/docker"
)

// Run in both workspace and standalone mode. Pinned releases need a distinct
// dot encoding; versions with separate template syntax retain the original name.
func TestOpenSandboxTemplateWireContract(t *testing.T) {
	server, err := opensandbox.New("http://127.0.0.1:1", "test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	local, err := osbdocker.New(osbdocker.Config{Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"python", "python-3", "pythond3", "python.3", "python..3"}
	for _, p := range []Backend{local, server} {
		a := New(p)
		seen := map[string]bool{}
		for _, name := range names {
			spec := sandbox.Spec{Request: "req-13", Template: name, Image: "image", CPU: 1, MemoryMiB: 128, Expires: time.Now().Add(time.Minute)}
			wire := a.toIsleSpec(spec)
			if err := wire.Validate(isle.Capabilities{}); err != nil || seen[wire.Template] || wire.Request != spec.Request {
				t.Fatalf("%T encoded %q as %q: %v", p, name, wire.Template, err)
			}
			seen[wire.Template] = true
			wire.Request = "r.1"
			if err = wire.Validate(isle.Capabilities{}); !errors.Is(err, isle.ErrInvalid) {
				t.Fatal("request ID widened")
			}
		}
	}
}

func TestUnknownRollbackTakesPriority(t *testing.T) {
	for _, cause := range []error{isle.ErrDenied, isle.ErrInvalid, isle.ErrMissing, isle.ErrUnsupported} {
		err := mapErr(errors.Join(cause, isle.ErrUnknown))
		if !errors.Is(err, sandbox.ErrUnknown) || errors.Is(err, sandbox.ErrUnsupported) || errors.Is(err, sandbox.ErrInvalid) || errors.Is(err, sandbox.ErrDenied) || errors.Is(err, sandbox.ErrMissing) {
			t.Fatalf("definitive outcome for %v", err)
		}
	}
}

// The regression used to fail before either OpenSandbox backend contacted its
// API. A backend refusal is deliberate here so this test allocates nothing.
func TestDottedNameReachesBothOpenSandboxBackends(t *testing.T) {
	var serverCalls, engineCalls atomic.Int32
	refuse := func(c *atomic.Int32) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { c.Add(1); w.WriteHeader(http.StatusForbidden) })
	}
	srv := httptest.NewServer(refuse(&serverCalls))
	defer srv.Close()
	osb, err := opensandbox.New(srv.URL, "test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("/tmp", "atoll-template-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "engine.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: refuse(&engineCalls)}
	go server.Serve(ln)
	defer server.Close()
	local, err := osbdocker.New(osbdocker.Config{Socket: sock, Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	s := sandbox.Spec{Request: "request", Template: "python.3", Image: "image", CPU: 1, MemoryMiB: 128, Egress: &sandbox.Egress{}, Expires: time.Now().Add(time.Minute)}
	for _, test := range []struct {
		p     Backend
		calls *atomic.Int32
	}{{osb, &serverCalls}, {local, &engineCalls}} {
		if _, err := New(test.p).Create(t.Context(), s); err == nil || test.calls.Load() == 0 {
			t.Fatalf("%T rejected a dotted name before reaching its API: %v", test.p, err)
		}
	}
}
