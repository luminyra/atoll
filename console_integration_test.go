//go:build integration

package atoll

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// An AI works with the sandboxes of whoever signed it in, and the log tells
// that it did.
func TestConsole(t *testing.T) {
	s := ready(t, newFake(), Config{})
	var log bytes.Buffer
	h, err := s.ConsoleHandler("v1", slog.New(slog.NewJSONHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := tool(t, h, "alice", "list_templates", nil); got.isError || !strings.Contains(got.text, `"build"`) {
		t.Fatalf("a read: %+v", got)
	}
	if log.Len() != 0 {
		t.Errorf("a read is logged: %s", &log)
	}

	order := map[string]any{"template": "build", "ttl_seconds": 60, "env": map[string]any{"SECRET": "hush"}, "idempotency_key": "one"}
	made := tool(t, h, "alice", "create_lease", order)
	id, _ := made.body["id"].(string)
	if made.isError || id == "" {
		t.Fatalf("a lease: %+v", made)
	}
	if again := tool(t, h, "alice", "create_lease", order); again.body["id"] != id {
		t.Errorf("the same key made %+v", again)
	}
	sweep(t, s)
	if got := tool(t, h, "alice", "list_leases", map[string]any{"active": true}); !strings.Contains(got.text, id) || got.body["active_only"] != true {
		t.Errorf("active leases: %+v", got)
	}
	if got := tool(t, h, "alice", "extend_lease", map[string]any{"id": id, "ttl_seconds": 600}); got.isError || got.body["expires_at"] == made.body["expires_at"] {
		t.Errorf("extended: %+v", got)
	}
	// Nobody else's AI gets at it.
	if got := tool(t, h, "bob", "stop_lease", map[string]any{"id": id}); !got.isError || got.body["status"] != float64(403) {
		t.Errorf("bob: %+v", got)
	}
	if got := tool(t, h, "alice", "stop_lease", map[string]any{"id": id}); got.isError {
		t.Errorf("stop: %+v", got)
	}
	state(t, s, "alice", id, "stopping")

	var last struct {
		App     string `json:"app.id"`
		User    string `json:"user.id"`
		Request struct {
			Method, Path string
			Agent        string `json:"user_agent"`
		}
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 5 || last.App != "app" || last.User != "alice" || last.Request.Method+" "+last.Request.Path != "DELETE /v1/leases/"+id ||
		last.Request.Agent != "mcp deck-mcp (claude-code/2.1)" {
		t.Errorf("%d records, the last %+v", len(lines), last)
	}
	if strings.Contains(log.String(), "hush") {
		t.Error("an argument is logged")
	}
}
