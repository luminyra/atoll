package http

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/dock/httptools/httptoolstest"
)

// Each route has a tool, or a reason to have none.
func TestEveryRouteHasATool(t *testing.T) {
	const (
		commands = "Deck runs no commands in sandboxes"
		files    = "Deck moves no files, and a tool cannot"
	)
	tools := consoleTools()
	httptoolstest.Complete(t, slices.Collect(maps.Keys(Endpoints(new(sandboxes.Service)))), tools, map[string]string{
		"GET /v1/leases/{id}":                        "Deck does not call it; list_leases has the same",
		"POST /v1/leases/{id}/commands":              commands,
		"GET /v1/leases/{id}/commands":               commands,
		"GET /v1/leases/{id}/commands/{cid}":         commands,
		"GET /v1/leases/{id}/commands/{cid}/output":  commands,
		"POST /v1/leases/{id}/commands/{cid}/cancel": commands,
		"PUT /v1/leases/{id}/files":                  files,
		"GET /v1/leases/{id}/files":                  files,
		"DELETE /v1/leases/{id}/files":               files,
		"GET /v1/leases/{id}/files/list":             files,
		"GET /v1/leases/{id}/files/real":             files,
	})
	// Deck's MCP server goes by the words.
	for _, tool := range tools {
		if strings.Contains(tool.Name, "isle") != (tool.Name == "get_isle_stats") {
			t.Errorf("%s is taken for a tool of isle, or is not", tool.Name)
		}
	}
}
