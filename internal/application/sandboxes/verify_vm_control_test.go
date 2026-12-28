package sandboxes

import (
	"bufio"
	"context"
	"crypto/rand"
	"net"
	"net/netip"
	"os/exec"
	"testing"
	"time"
)

type localProbeRouter struct{ MicroVMProbeRouter }

func (localProbeRouter) DialMicroVMProbe(ctx context.Context, _ string, endpoint netip.AddrPort) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp4", endpoint.String())
}

func TestMicroVMControllerToPythonListener(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires the probe image's Python 3 runtime")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := vmProbeIdentity{rand.Text(), rand.Text()}
	// Run the embedded listener on a disposable loopback port. No Cube worker
	// or host network changes are required for this protocol test.
	script := vmProbeScript + "\nwith socket.socket() as listener:\n    listener.bind(('127.0.0.1', 0))\n    print(listener.getsockname()[1], flush=True)\n    serve(listener, sys.argv[2])\n"
	cmd := exec.CommandContext(ctx, python, "-I", "-u", "-c", script, "test", id.challenge+" "+id.response)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	lines := bufio.NewScanner(pipe)
	if !lines.Scan() {
		t.Fatal("Python listener did not report its port", lines.Err())
	}
	ep, err := netip.ParseAddrPort("127.0.0.1:" + lines.Text())
	if err != nil {
		t.Fatal(err)
	}
	if !lines.Scan() || lines.Text() != "listening" {
		t.Fatal("Python listener did not start", lines.Err())
	}
	for _, tc := range []struct {
		name  string
		probe vmProbeIdentity
		ok    bool
	}{
		{"correct", id, true},
		{"wrong challenge", vmProbeIdentity{rand.Text(), id.response}, false},
		{"wrong listener", vmProbeIdentity{id.challenge, rand.Text()}, false},
		{"correct after rejection", id, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.probe.confirm(ctx, localProbeRouter{}, "scratch", ep)
			if (err == nil) != tc.ok {
				t.Fatalf("expected success %t, got %v", tc.ok, err)
			}
		})
	}
}
