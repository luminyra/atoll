package http

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/dock"
	"github.com/luminyra/dock/httptools"
	"github.com/luminyra/errs"
	"github.com/luminyra/sl"
	"github.com/luminyra/trans"
)

// ConsolePath is where every service that Deck manages serves its operations
// to the AI of whoever signed it in.
const ConsolePath = "/console/mcp"

// consoleTimeout ends a call before the server's WriteTimeout would drop its
// answer.
const consoleTimeout = 50 * time.Second

const consoleInstructions = `atoll gives its callers short-lived sandboxes. A lease is one sandbox, made from a template that an operator published, and it ends by itself when it expires.
Everyone sees the leases they created themselves, and no others. Those of agents belong to the agents.`

type consoleCaller struct{}

// ConsoleHandler serves what Deck's pages of atoll and isle do as MCP tools. A
// call is a request to Handler with the caller's token, so that both have the
// same rights and limits. logger gets a record of each change, with the caller
// and the MCP client: leases have no audit trail of their own.
func ConsoleHandler(svc *sandboxes.Service, version string, logger *slog.Logger) (http.Handler, error) {
	api := Handler(svc)
	logged := sl.HTTPMiddleware(logger, sl.HTTPConfig{Skip: func(r *http.Request) bool { return r.Method == http.MethodGet }})
	endpoint, err := httptools.New(httptools.Config{
		Handler: logged(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, _ := r.Context().Value(consoleCaller{}).(sandbox.Caller)
			sl.AddRequestAttrs(r.Context(), slog.String("app.id", c.App), slog.String("user.id", c.ID))
			api.ServeHTTP(w, r)
		})),
		Tools:        consoleTools(),
		Authenticate: func(next http.Handler) http.Handler { return authenticated(svc, next) },
		Server:       dock.Options{Name: "atoll", Version: version, Instructions: consoleInstructions, Timeout: consoleTimeout},
	})
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// atoll listens on loopback, behind a proxy that may pass its own name
		// on, which dock would refuse there. That guards servers without
		// authentication against rebound names; every request here has a token.
		r = r.WithContext(r.Context())
		r.Host = "localhost"
		endpoint.ServeHTTP(w, r)
	}), nil
}

// authenticated lets through whom the API knows, and answers anyone else as
// the API does.
func authenticated(svc *sandboxes.Service, next http.Handler) http.Handler {
	return trans.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			return errs.New("no bearer token", trans.Status(trans.Unauthenticated))
		}
		c, err := svc.Authenticate(r.Context(), token)
		if err != nil {
			if CodeOf(err) == trans.Unauthenticated {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			return Problem(err)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), consoleCaller{}, c)))
		return nil
	})
}

// consoleTools are the operations of Deck's pages of atoll and isle, which are
// those in its deploy/atoll.routes and deploy/isle.routes. Deck's MCP server
// tells the two apart by the word isle in the name, so no tool of atoll has it.
func consoleTools() []httptools.Tool {
	text, number := dock.String, dock.Integer
	lease := dock.Required("id", text().Describe("The lease's ID, from list_leases."))
	ttl := func(what string) dock.Schema {
		return number().With("minimum", 1).With("maximum", 86400).Describe(what)
	}
	return []httptools.Tool{
		{
			Name: "list_templates", Route: "GET /v1/templates", Input: dock.Object(),
			Description: "Lists the templates that the caller may create sandboxes from: their CPUs, memory and disk, how long a sandbox lasts by default and at most, " +
				"which domains it reaches, and whether it allows previews.",
		},
		{
			Name: "list_leases", Route: "GET /v1/leases",
			Input: dock.Object(dock.Optional("active", dock.Boolean().Describe("True to leave out the leases that ended. Otherwise they count among the 100."))),
			Description: "Lists the caller's own latest 100 leases, newest first, with their state, resources and end. queued and starting become running in seconds. " +
				"end_reason says why a lease ended.",
		},
		{
			Name: "create_lease", Route: "POST /v1/leases", Annotations: httptools.Write(),
			Description: "Creates a sandbox from a template, and returns its lease, which list_leases shows running within seconds. It counts against the caller's quota until it ended. " +
				"Needs the role sandbox_builder in the app, and in the organization that the caller acts in, or fails with 403.",
			Input: dock.Object(
				dock.Required("template", text().Describe("The template's name, from list_templates.")),
				dock.Optional("ttl_seconds", ttl("How long the sandbox lasts, up to max_ttl_seconds of the template. Left out, default_ttl_seconds.")),
				dock.Optional("env", dock.Schema{"type": "object", "additionalProperties": text()}.
					Describe("Environment variables of the sandbox, at most 64. Programs in it can read them.")),
				dock.Required("idempotency_key", text().With("minLength", 1).With("maxLength", 128).
					Describe("Makes the creation happen once. Make up a new one, such as a UUID, for each sandbox that you mean, and repeat it only to repeat a call whose outcome you do not know: "+
						"atoll then returns the same lease.")),
			),
			Params: map[string]httptools.Param{"idempotency_key": {In: httptools.InHeader, Name: "Idempotency-Key"}},
		},
		{
			Name: "extend_lease", Route: "POST /v1/leases/{id}/extend", Annotations: httptools.Write(),
			Description: "Has a running sandbox last longer: it then ends ttl_seconds from now. It never ends sooner than before, and not after max_expires_at of the lease. " +
				"Compare expires_at of the answer. Needs the role sandbox_builder.",
			Input: dock.Object(lease, dock.Required("ttl_seconds", ttl("How long it is to last from now."))),
		},
		{
			Name: "stop_lease", Route: "DELETE /v1/leases/{id}", Input: dock.Object(lease), Annotations: httptools.Destroy(),
			Description: "Ends a sandbox: its programs stop, its files are deleted and its previews close. This cannot be undone. The lease is stopping until the sandbox is gone. Ending one that ended is no error.",
		},
		{
			Name: "list_previews", Route: "GET /v1/leases/{id}/previews", Input: dock.Object(lease),
			Description: "Lists the open preview links of a sandbox: which port each shows and until when, without the address, which only create_preview tells. mode says whether this atoll serves previews.",
		},
		{
			Name: "create_preview", Route: "POST /v1/leases/{id}/previews", Annotations: httptools.Write(),
			Description: "Makes a link to a web page that a program in a running sandbox serves. Whoever has the url gets in, without signing in, until it expires, and only this answer shows it. " +
				"The template must allow previews.",
			Input: dock.Object(lease,
				dock.Required("port", number().With("minimum", 1).With("maximum", 65535).Describe("The port that the program listens on.")),
				dock.Optional("ttl_seconds", ttl("How long the link works, an hour when left out, and never longer than the sandbox may last.")),
			),
		},
		{
			Name: "close_preview", Route: "DELETE /v1/leases/{id}/previews/{pid}", Annotations: httptools.Destroy(),
			Description: "Closes a preview link at once, for whoever has it. The program in the sandbox goes on.",
			Input:       dock.Object(lease, dock.Required("preview_id", text().Describe("The preview's ID, from list_previews."))),
			Params:      map[string]httptools.Param{"preview_id": {In: httptools.InPath, Name: "pid"}},
		},
		{
			Name: "get_isle_stats", Route: "GET /v1/leases/{id}/stats", Input: dock.Object(lease),
			Description: "Measures what the container of a running sandbox uses now: CPU, where 100 is one core and null means that it is too early to tell, memory and block I/O in bytes, and processes. " +
				"Fails with 409 when the sandbox does not run, and with 400 on a backend that has no such numbers.",
		},
	}
}
