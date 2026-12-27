package atoll

import (
	"errors"
	"net/http"
	"testing"
)

func TestStats(t *testing.T) {
	t.Parallel()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("wrong stats request")
		}
		switch r.URL.Path {
		case "/v1/leases/live/stats":
			write(w, 200, `{"at":"2026-12-27T12:01:02Z","cpu":0,"cpuLimit":2,"memory":100,"memoryLimit":1024,"pids":4,"readBytes":5,"writeBytes":9}`)
		case "/v1/leases/new/stats":
			write(w, 200, `{"cpu":null}`)
		default:
			write(w, 403, `{"message":"denied"}`)
		}
	})
	s, err := c.Sandbox("live").Stats(t.Context())
	if err != nil || s.At.IsZero() || s.CPU == nil || *s.CPU != 0 || s.CPULimit != 2 || s.Memory != 100 || s.MemoryLimit != 1024 || s.PIDs != 4 || s.ReadBytes != 5 || s.WriteBytes != 9 {
		t.Fatal(s, err)
	}
	if s, err := c.Sandbox("new").Stats(t.Context()); err != nil || s.CPU != nil {
		t.Fatal("missing CPU became zero")
	}
	if _, err := c.Sandbox("other").Stats(t.Context()); !errors.Is(err, ErrDenied) {
		t.Fatal("expected denied", err)
	}
}
