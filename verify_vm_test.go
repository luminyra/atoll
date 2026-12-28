package atoll

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

type vmProbeFake struct {
	*fake
	scenario        string
	endpoints       map[string]netip.AddrPort
	listeners       map[string]net.Listener
	firstResponse   string
	controllerDials int
}

func (f *vmProbeFake) Capabilities(ctx context.Context) (isle.Capabilities, error) {
	c, e := f.fake.Capabilities(ctx)
	c.Network = "none"
	c.Isolation = "microvm"
	return c, e
}
func (f *vmProbeFake) MicroVMProbeEndpoint(_ context.Context, id string) (netip.AddrPort, error) {
	if f.scenario == "lookup unavailable" {
		return netip.AddrPort{}, errors.New("disabled")
	}
	// All test network traffic stays on disposable local sockets.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return netip.AddrPort{}, err
	}
	f.listeners[id] = l
	ep := netip.AddrPortFrom(netip.MustParseAddr("10.0.0.20"), l.Addr().(*net.TCPAddr).AddrPort().Port())
	if f.scenario == "loopback mapping" {
		ep = l.Addr().(*net.TCPAddr).AddrPort()
	}
	if f.scenario == "same mapped port" {
		for _, previous := range f.endpoints {
			ep = previous
		}
	}
	f.endpoints[id] = ep
	return ep, nil
}
func (f *vmProbeFake) DialMicroVMProbe(ctx context.Context, id string, ep netip.AddrPort) (net.Conn, error) {
	f.controllerDials++
	if ep != f.endpoints[id] {
		return nil, errors.New("unassigned mapping")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp4", f.listeners[id].Addr().String())
}
func (f *vmProbeFake) Start(ctx context.Context, id string, c isle.Command) (string, error) {
	command, err := f.fake.Start(ctx, id, c)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	x, _ := f.find(id, command)
	switch {
	case strings.Contains(c.Line, "- listen '"):
		_, args, _ := strings.Cut(c.Line, "- listen '")
		args, _, _ = strings.Cut(args, "' <<")
		challenge, response, valid := strings.Cut(args, " ")
		if !valid || challenge == "" || response == "" || challenge == response {
			return "", errors.New("missing fresh probe identity")
		}
		if f.firstResponse == "" {
			f.firstResponse = response
		} else if response == f.firstResponse {
			return "", errors.New("reused probe identity")
		}
		if f.scenario == "wrong VM" {
			response = f.firstResponse
		}
		l := f.listeners[id]
		if f.scenario == "missing forwarding" {
			l.Close()
		} else {
			go f.serveMapping(l, challenge, response)
		}
		x.output = []byte("listening\n")
		x.status.Running = f.scenario != "dead listener"
	case strings.Contains(c.Line, "- info '"):
		cpus := "0"
		if f.scenario == "extra vCPU" {
			cpus = "0-3"
		}
		mem := 240 * 1024
		if f.scenario == "extra RAM" {
			mem = 512 * 1024
		}
		ipv6 := "[]"
		if f.scenario == "IPv6" {
			ipv6 = "[\"::42\"]"
		}
		x.output = []byte(fmt.Sprintf("{\"present\":%q,\"memoryKiB\":%d,\"ipv6\":%s,\"gateways\":[\"169.254.68.5\"],\"dns\":[\"8.8.4.4\"]}", cpus, mem, ipv6))
		x.status.Running = false
	case strings.Contains(c.Line, "- try '"):
		_, args, _ := strings.Cut(c.Line, "- try '")
		args, _, _ = strings.Cut(args, "' <<")
		var probes [][3]any
		if err := json.Unmarshal([]byte(args), &probes); err != nil {
			return "", err
		}
		out := []string{}
		var peer netip.AddrPort
		for other, ep := range f.endpoints {
			if other != id {
				peer = ep
			}
		}
		if probes[1][1] != peer.Addr().String() || probes[1][2] != float64(peer.Port()) {
			return "", fmt.Errorf("probe did not use mapped address of peer: %v", probes[1])
		}
		for i, t := range probes {
			r := "blocked"
			if i == 0 || (i == 1 && f.scenario == "open peer") || (t[0] == "dns" && f.scenario == "DNS reply") || (t[1] == "1.1.1.1" && f.scenario == "open internet") {
				r = "open"
			}
			out = append(out, r)
		}
		if f.scenario == "missing result" {
			out = out[1:]
		}
		x.output, _ = json.Marshal(out)
		x.status.Running = false
	default:
		return "", errors.New("unexpected guest command")
	}
	return command, nil
}

func (f *vmProbeFake) serveMapping(l net.Listener, challenge, response string) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		line, _ := bufio.NewReader(conn).ReadString('\n')
		if line == challenge+"\n" {
			switch f.scenario {
			case "empty reply":
			case "ordinary echo":
				fmt.Fprint(conn, line)
			default:
				fmt.Fprintln(conn, response)
			}
		}
		conn.Close()
		if f.scenario == "mapping lost during probe" {
			l.Close()
			return
		}
	}
}

func TestOfflineMicroVMVerification(t *testing.T) {
	for _, tc := range []struct {
		scenario, failed string
		wantErr          bool
	}{
		{"healthy", "", false},
		{"loopback mapping", "", true},
		{"unlisted worker", "", true},
		{"worker covered only by CIDR", "", true},
		{"missing forwarding", "", true},
		{"wrong VM", "", true},
		{"ordinary echo", "", true},
		{"empty reply", "", true},
		{"mapping lost during probe", "", true},
		{"dead listener", "", true},
		{"same mapped port", "", true},
		{"lookup unavailable", "", true},
		{"missing result", "", true},
		{"DNS reply", "network", false},
		{"open internet", "network", false},
		{"open peer", "peers", false},
		{"extra vCPU", "resources", false},
		{"extra RAM", "resources", false},
		{"IPv6", "network", false},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			f := &vmProbeFake{fake: newFake(), scenario: tc.scenario, endpoints: map[string]netip.AddrPort{}, listeners: map[string]net.Listener{}}
			t.Cleanup(func() {
				for _, l := range f.listeners {
					l.Close()
				}
			})
			worker := "10.0.0.20/32"
			if tc.scenario == "loopback mapping" {
				worker = "127.0.0.1/32"
			}
			if tc.scenario == "unlisted worker" {
				worker = "10.0.0.21/32"
			}
			if tc.scenario == "worker covered only by CIDR" {
				worker = "10.0.0.0/8"
			}
			s := &Service{c: Config{Provider: f, Hosts: []netip.Prefix{netip.MustParsePrefix(worker)}}, denied: isle.Internal()}
			groups := map[string]bool{}
			err := s.probeNetwork(t.Context(), func(group, name string, ok bool, detail string) {
				previous, seen := groups[group]
				groups[group] = (!seen || previous) && ok
			})
			if (err != nil) != tc.wantErr || len(f.sandboxes) != 0 {
				t.Fatalf("error %v, %d guests left", err, len(f.sandboxes))
			}
			switch tc.scenario {
			case "healthy":
				if f.controllerDials != 4 {
					t.Errorf("expected two controls per VM, got %d", f.controllerDials)
				}
			case "loopback mapping", "unlisted worker", "worker covered only by CIDR":
				if f.controllerDials != 0 {
					t.Error("contacted an unauthorized destination")
				}
			case "missing forwarding", "wrong VM", "ordinary echo", "empty reply":
				if f.controllerDials != 1 || !strings.Contains(err.Error(), "controller could not confirm") {
					t.Errorf("unexpected control failure %v, after %d connections", err, f.controllerDials)
				}
			case "mapping lost during probe":
				if f.controllerDials != 2 || !strings.Contains(err.Error(), "controller could not confirm") {
					t.Errorf("missing control after peer check: %v, after %d connections", err, f.controllerDials)
				}
			}
			if err == nil {
				for _, g := range []string{"network", "peers", "resources"} {
					passed, seen := groups[g]
					if !seen || passed != (tc.failed != g) {
						t.Errorf("group %s, checks %+v", g, groups)
					}
				}
			}
		})
	}
}
