//go:build integration

package atoll

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/wake"
)

const (
	oldBackend  = "*isle.OpenSandbox:http://localhost:8080|blue"
	oldRevision = "5d0c23c83fe0bcc55443769050ad607e994791bad109c86556ad615f1a30f169"
)

// testdata/v0.1.0 is the unmodified migration from the released Go module.
func v010Database(t *testing.T) *cask.DB {
	t.Helper()
	db := database(t)
	if err := db.Migrate(t.Context(), os.DirFS("testdata/v0.1.0")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec("INSERT INTO controller_binding VALUES (true,$1,$2)", oldBackend, oldRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(`INSERT INTO leases(id,tenant,actor,request,decision,template,desired,actual,expires,
 backend,revision,external_id,generation,result,checks,checked_at,failure)
 SELECT '01930000-0000-7000-8000-000000000001','app/org/org','alice','old','allow-1','retired','gone','gone',now(),
 backend,revision,'box',7,'result-1',0,NULL,'' FROM controller_binding;
INSERT INTO leases(id,tenant,actor,request,decision,template,desired,actual,expires,backend,revision,checks,checked_at,failure)
 SELECT '01930000-0000-7000-8000-000000000002','app/user/dave','dave','absent','allow-2','retired','gone','gone',now(),
 backend,revision,3,now(),'not_visible' FROM controller_binding;
INSERT INTO lease_resolutions(lease_id,operator_id,evidence_ref,checks)
 SELECT id,'operator','record-7',checks FROM leases WHERE request='absent'`); err != nil {
		t.Fatal(err)
	}
	return db
}

func v010Snapshot(t *testing.T, db *cask.DB, prefix string) string {
	t.Helper()
	var out string
	for _, table := range []string{"leases", "controller_binding", "lease_resolutions", "cask_migrations"} {
		var part string
		if err := db.Pool().QueryRow("SELECT jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x))::text FROM " + prefix + table + " x").Scan(&part); err != nil {
			t.Fatal(err)
		}
		out += part
	}
	return out
}

func TestUpgradeV010(t *testing.T) {
	ctx, db := t.Context(), v010Database(t)
	before := v010Snapshot(t, db, "")
	p := newFake()
	cfg := Config{Provider: p, Identity: cast(), Hosts: testHosts, BackendID: "demo"}
	if _, err := New(ctx, db, cfg); !errors.Is(err, cask.ErrChecksum) {
		t.Fatalf("an ordinary start must not convert v0.1.0: %v", err)
	}
	if err := UpgradeV010(ctx, db, oldBackend, oldRevision, " "); err == nil {
		t.Fatal("upgraded without a reference to the provider checks")
	}
	if err := UpgradeV010(ctx, db, oldBackend, oldRevision, "ticket-123"); err != nil {
		t.Fatal(err)
	}
	if err := UpgradeV010(ctx, db, oldBackend, oldRevision, "ticket-123"); !errors.Is(err, cask.ErrChecksum) {
		t.Fatalf("second upgrade = %v", err)
	}
	if count, err := db.Get[int](ctx, "SELECT count(*) FROM cask_migrations WHERE version BETWEEN 1 AND 5 AND finished_at IS NOT NULL"); err != nil || count != 5 {
		t.Fatalf("completed migrations before restart: %d, %v", count, err)
	}
	for _, statement := range []string{"TRUNCATE v010_lease_resolutions", "DELETE FROM v010_leases WHERE request='old'", "UPDATE v010_controller_binding SET revision='other'", "DELETE FROM v010_cask_migrations"} {
		if _, err := db.Pool().Exec(statement); err == nil {
			t.Fatalf("archive accepted %s", statement)
		}
	}
	s := open(t, db, cfg)
	if err := s.Admits(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("unverified backend admits leases: %v", err)
	}
	if offers, err := s.Offers(ctx, "alice"); err != nil || len(offers) != 0 {
		t.Fatal(offers, err)
	}
	if leases, err := s.List(ctx, "alice"); err != nil || len(leases) != 0 {
		t.Fatal(leases, err)
	}
	attest(t, s, "1", true, true)
	if _, err := s.Publish(ctx, "op", build); err != nil {
		t.Fatal(err)
	}
	for token, key := range map[string]string{"alice": "old", "dave": "absent"} {
		if _, err := s.Apply(ctx, token, key, Order{Template: "build"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("archived request %q: %v", key, err)
		}
	}
	sweep(t, s)
	if p.created != 0 {
		t.Fatal("an archived request started a sandbox")
	}
	begin(t, s, "bob", "old")   // same organization, another actor
	begin(t, s, "moved", "old") // same actor, another organization
	fresh := begin(t, s, "alice", "fresh")
	s = open(t, db, cfg)
	if replay, err := s.Apply(ctx, "alice", "fresh", Order{Template: "build"}); err != nil || replay.ID != fresh.ID {
		t.Fatal(replay, err)
	}
	if _, err := s.Apply(ctx, "alice", "old", Order{Template: "build"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("archived request after restart: %v", err)
	}
	if got := v010Snapshot(t, db, "v010_"); got != before {
		t.Fatal("archived history differs from v0.1.0")
	}
	if ok, err := db.Get[bool](ctx, `SELECT EXISTS (SELECT FROM wake_events WHERE actor_id=session_user AND action='schema.upgrade' AND attrs->>'evidence'='ticket-123')`); err != nil || !ok {
		t.Fatalf("upgrade audit event: %t, %v", ok, err)
	}
	if report, err := s.audit.Verify(ctx, wake.DefaultStream); err != nil || report.Checked < 2 {
		t.Fatal(report, err)
	}
}

func TestUpgradeV010RollsBackOnAuditFailure(t *testing.T) {
	ctx, db := t.Context(), v010Database(t)
	before := v010Snapshot(t, db, "")
	hook := func(ctx context.Context, s cask.Statement) (context.Context, func(error)) {
		if strings.HasPrefix(s.SQL, "INSERT INTO wake_events ") {
			stopped, cancel := context.WithCancel(ctx)
			cancel()
			return stopped, nil
		}
		return ctx, nil
	}
	interrupted, err := cask.New(db.Pool(), cask.Config{Dialect: cask.Postgres, Hook: hook})
	if err != nil {
		t.Fatal(err)
	}
	if err := UpgradeV010(ctx, interrupted, oldBackend, oldRevision, "ticket-123"); !errors.Is(err, context.Canceled) {
		t.Fatalf("upgrade with interrupted audit = %v", err)
	}
	if before != v010Snapshot(t, db, "") {
		t.Fatal("old installation changed")
	}
	if err := UpgradeV010(ctx, db, oldBackend, oldRevision, "ticket-123"); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}

func TestUpgradeV010RejectsOrRollsBack(t *testing.T) {
	for name, change := range map[string]string{
		"checksum":         "UPDATE cask_migrations SET checksum=repeat('0',64)",
		"renamed":          "UPDATE cask_migrations SET name='0001_other.sql'",
		"unfinished":       "UPDATE cask_migrations SET finished_at=NULL",
		"mixed":            "INSERT INTO cask_migrations VALUES (2,'0002_more.sql','other',now(),now())",
		"backend":          "UPDATE controller_binding SET backend='other'",
		"revision":         "UPDATE controller_binding SET revision='other'",
		"running":          "UPDATE leases SET actual='running' WHERE request='old'",
		"uncertain":        "UPDATE leases SET actual='uncertain',expires=now()-interval '1 day' WHERE request='absent'",
		"desired":          "UPDATE leases SET desired='running' WHERE request='old'",
		"late DDL failure": "CREATE TABLE previews (name text)",
	} {
		t.Run(name, func(t *testing.T) {
			db := v010Database(t)
			if _, err := db.Pool().Exec(change); err != nil {
				t.Fatal(err)
			}
			before := v010Snapshot(t, db, "")
			if err := UpgradeV010(t.Context(), db, oldBackend, oldRevision, "ticket-123"); err == nil {
				t.Fatal("accepted an unsafe upgrade")
			}
			if before != v010Snapshot(t, db, "") {
				t.Fatal("old installation changed")
			}
			if ok, err := db.Get[bool](t.Context(), "SELECT to_regclass('v010_leases') IS NULL AND to_regclass('templates') IS NULL"); err != nil || !ok {
				t.Fatalf("partial archive or schema: %v", err)
			}
		})
	}
}
