package atoll

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// toolAnswer is what the console's MCP endpoint makes of a call.
type toolAnswer struct {
	status  int
	isError bool
	text    string
	body    map[string]any
}

// console sends one MCP request to h, through a listener on loopback and by
// the name of a proxy in front of it.
func console(t *testing.T, h http.Handler, token, method string, params any) (int, map[string]any) {
	t.Helper()
	server := httptest.NewServer(h)
	defer server.Close()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+ConsolePath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Host = "atoll.example.com"
	for k, v := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "User-Agent": "deck-mcp (claude-code/2.1)"} {
		r.Header.Set(k, v)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("%s: %d, %v", method, res.StatusCode, err)
	}
	return res.StatusCode, out
}

func tool(t *testing.T, h http.Handler, token, name string, arguments map[string]any) toolAnswer {
	t.Helper()
	status, out := console(t, h, token, "tools/call", map[string]any{"name": name, "arguments": arguments})
	result, _ := out["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("%s: %d %v", name, status, out)
	}
	a := toolAnswer{status: status}
	a.isError, _ = result["isError"].(bool)
	a.text, _ = content[0].(map[string]any)["text"].(string)
	_ = json.Unmarshal([]byte(a.text), &a.body)
	return a
}

// Whoever has no good token learns nothing, and the role that the API asks for
// is asked for here.
func TestConsoleAuthenticates(t *testing.T) {
	var log bytes.Buffer
	s := &Service{c: Config{Identity: cast()}}
	s.c.Limits.Fill()
	h, err := s.ConsoleHandler("v1", slog.New(slog.NewJSONHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]int{"": 401, "stranger": 401, "offline": 503} {
		for _, method := range []string{"tools/list", "tools/call"} {
			status, out := console(t, h, token, method, map[string]any{"name": "list_leases"})
			if status != want || out["result"] != nil {
				t.Errorf("%s as %q: %d %v", method, token, status, out)
			}
		}
	}
	status, out := console(t, h, "alice", "tools/list", nil)
	result, _ := out["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if status != 200 || len(tools) != 9 || result["nextCursor"] != nil {
		t.Fatalf("tools/list: %d, %d tools", status, len(tools))
	}
	refused := tool(t, h, "retired", "create_lease", map[string]any{"template": "build", "idempotency_key": "k"})
	if !refused.isError || refused.body["status"] != float64(http.StatusForbidden) {
		t.Errorf("without the role: %+v", refused)
	}
	invalid := tool(t, h, "alice", "create_preview", map[string]any{"id": "not-a-uuid", "port": 80})
	if !invalid.isError || !strings.Contains(invalid.text, "malformed ID") {
		t.Errorf("an error of the API: %+v", invalid)
	}
}
