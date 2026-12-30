//go:build integration

package integration

import (
	"slices"
	"sync"
	"testing"
	"time"

	atoll "github.com/luminyra/atoll/sdk/go"
)

// TestSpeed measures what a caller waits for: from asking for a sandbox to
// the end of its first command, through all of atoll.
func TestSpeed(t *testing.T) {
	if out, err := verify(); err != nil {
		t.Fatal(err, out)
	}
	if err := w.publish("fast", 1, "warm = 3"); err != nil {
		t.Fatal(err)
	}
	callers := []string{"alice", "carol", "dave", "erin"} // each a tenant
	round := func(who []string, template string) (all []time.Duration) {
		var wait sync.WaitGroup
		var mu sync.Mutex
		for _, name := range who {
			wait.Go(func() {
				began := time.Now()
				s, err := w.people[name].client.Create(t.Context(), atoll.Order{Template: template})
				if err != nil {
					t.Error(err)
					return
				}
				got := time.Since(began)
				c, err := s.Start(t.Context(), atoll.Run{Command: "true"})
				if err == nil {
					_, err = c.Wait(t.Context())
				}
				if err != nil {
					t.Error(err)
				}
				t.Logf("%s: runs after %v, first command over after %v", template, got.Round(time.Millisecond), time.Since(began).Round(time.Millisecond))
				mu.Lock()
				all = append(all, got)
				mu.Unlock()
				stop(t, s)
			})
		}
		wait.Wait()
		slices.Sort(all)
		return all
	}
	one, three := callers[:1], callers[:3]
	round(one, "shell")
	cold := round(one, "shell")
	round(three, "fast")
	time.Sleep(8 * time.Second) // atoll fills up
	warm := round(one, "fast")
	time.Sleep(6 * time.Second)
	many := round(three, "fast")
	t.Logf("made on demand %v; kept in advance: one %v, three at once %v", cold, warm, many)
	if len(cold) == 0 || len(many) < 3 || many[1] > 500*time.Millisecond || cold[0] > 2*time.Second {
		t.Error("too slow")
	}
}
