//go:build integration

package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/cask/postgres"
)

// wardOf answers as ward's HTTP side does: key is of app, and only here is
// still there.
func wardOf(t *testing.T, app, key, here string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/revoke", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("client_id") != app || r.PostFormValue("client_secret") != key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
		}
	})
	mux.HandleFunc("GET /v1/{kind}/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != here {
			w.WriteHeader(http.StatusNotFound)
			reason := map[string]string{"users": "USER_NOT_FOUND", "machines": "MACHINE_NOT_FOUND"}[r.PathValue("kind")]
			_, _ = fmt.Fprintf(w, `{"details":[{"reason":%q,"domain":"ward.luminyra.dev"}]}`, reason)
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// Ward deleted users and a machine without atoll hearing of it, and an
// operator ends what they have.
func TestDeleteCallers(t *testing.T) {
	id := func(n int) string { return fmt.Sprintf("0193c3b0-0000-7000-8000-%012d", n) }
	here, gone, agent, limited := id(1), id(2), "machine_"+id(3), id(4)
	ward := wardOf(t, "app", "sk_1", here)
	url := casktest.URL(t, "ATOLL_TEST_DATABASE_URL")
	config := filepath.Join(t.TempDir(), "atoll.toml")
	if err := os.WriteFile(config, []byte("[ward.secret_keys]\napp = \"sk_1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := env(map[string]string{
		"ATOLL_DATABASE_URL": url, "ATOLL_PROVIDER": "opensandbox", "ATOLL_ORIGIN": ward.URL, "ATOLL_BACKEND_ID": "eu", "ATOLL_PROVIDER_KEY": "k",
		"ATOLL_ADDR": "127.0.0.1:0", "ATOLL_INTERNAL_ADDR": "127.0.0.1:0", "ATOLL_WARD_ORIGIN": ward.URL, "ATOLL_USERS": "internal", "ATOLL_NETWORK_HOSTS": "11.0.0.7",
		"ATOLL_AUTH_ISSUER": "https://ward.example", "ATOLL_AUTH_APPS": "app",
	})
	// atoll starts once, for the schema and its binding to the backend.
	ctx, stop := context.WithCancel(t.Context())
	bound, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- Run(ctx, []string{"-config", config}, Options{Log: io.Discard, Lookup: lookup, Started: func(map[string]net.Addr) { close(bound) }})
	}()
	select {
	case <-bound:
	case err := <-ended:
		t.Fatal(err)
	}
	stop()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}

	db, err := cask.Open(postgres.Driver, cask.PoolConfig{URL: url}, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(sql string, args cask.Args) {
		t.Helper()
		if _, err := db.Exec(t.Context(), sql, args); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO templates (name, current) VALUES ('t', 1)", nil)
	exec(`INSERT INTO template_versions (template, version, image, cpu, memory_mib, disk_mib, default_ttl_seconds, max_ttl_seconds, public, domains, created_by)
		VALUES ('t', 1, @image, 1, 128, 128, 60, 3600, false, '[]', 'test')`, cask.Args{"image": "alpine@sha256:" + strings.Repeat("0", 64)})
	for i, l := range []struct{ tenant, actor string }{
		{"app/user/" + here, here}, {"app/user/" + gone, gone}, {"app/org/o1", gone}, {"app/org/o1", agent}, {"apple/user/" + gone, gone},
	} {
		exec(`INSERT INTO leases (id, tenant, actor, request, input_hash, template, version, cpu, memory_mib, disk_mib, desired, actual, backend, expires, max_expires)
			SELECT @id::uuid, @tenant, @actor, @actor, '', 't', 1, 1, 128, 128, 'running', 'queued', backend, now() + interval '1 hour', now() + interval '1 hour' FROM controller_binding`,
			cask.Args{"id": id(100 + i), "tenant": l.tenant, "actor": l.actor})
	}
	exec("INSERT INTO quotas (tenant, leases, cpu, memory_mib) VALUES (@tenant, 1, 1, 128)", cask.Args{"tenant": "app/user/" + limited})
	running := func() int {
		t.Helper()
		n, err := db.Get[int](t.Context(), "SELECT count(*) FROM leases WHERE desired = 'running'")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		err := DeleteCallers(t.Context(), append(args, "-config", config), Options{Log: io.Discard, Lookup: lookup}, &out)
		return out.String(), err
	}

	out, err := run("app")
	if err != nil || !strings.Contains(out, "would delete 2 active leases") || !strings.Contains(out, "would delete a quota of their own") ||
		!strings.Contains(out, "Total: 3 to delete, 1 still at ward.") || running() != 5 {
		t.Fatalf("looking: %v, %d run\n%s", err, running(), out)
	}
	if out, err = run("app", gone, "-yes"); err != nil || !strings.Contains(out, "deleted 2 active leases") || running() != 3 {
		t.Fatalf("one: %v, %d run\n%s", err, running(), out)
	}
	// Who was handled is not listed again.
	if out, err = run("app", "-yes"); err != nil || strings.Contains(out, gone) || !strings.Contains(out, "Total: 2 deleted, 1 still at ward.") || running() != 2 {
		t.Fatalf("the rest: %v, %d run\n%s", err, running(), out)
	}
	if n, err := db.Get[int](t.Context(), "SELECT count(*) FROM quotas"); err != nil || n != 0 {
		t.Errorf("%d quotas, %v", n, err)
	}
	for _, args := range [][]string{{"other"}, {}} {
		if out, err := run(args...); err == nil || running() != 2 {
			t.Errorf("%v: accepted\n%s", args, out)
		}
	}
}
