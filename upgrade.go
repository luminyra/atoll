package atoll

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/luminyra/cask"
)

const v010Checksum = "8811a90f78513fc668c71b3f59545117021aaef5fd78472ba2f070c17f8c710f"

// UpgradeV010 archives a drained v0.1.0 installation and installs the current
// schema. Stop all controllers first. backend and revision must match the
// old controller_binding. evidence identifies the operator's independent
// check that no sandbox or create request remains on the old backend.
func UpgradeV010(ctx context.Context, db *cask.DB, backend, revision, evidence string) error {
	if db == nil || db.TxOf(ctx) != nil || strings.TrimSpace(backend) == "" || strings.TrimSpace(revision) == "" ||
		strings.TrimSpace(evidence) == "" || len(evidence) > 256 {
		return errors.New("atoll: upgrade needs a database outside a transaction, the old backend and revision, and an evidence reference of 1 to 256 bytes")
	}
	return db.Tx(ctx, func(ctx context.Context) error {
		tx := db.TxOf(ctx)
		// Use cask's migration lock and restrict every name to the selected
		// schema. A second schema on search_path may hold another service.
		if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '10s';
SELECT pg_advisory_xact_lock(-5764036340135294143);
SELECT set_config('search_path', quote_ident(current_schema()) || ', pg_temp', true);
LOCK TABLE cask_migrations, controller_binding, leases, lease_resolutions IN ACCESS EXCLUSIVE MODE NOWAIT`); err != nil {
			return err
		}
		var original bool
		if err := tx.QueryRowContext(ctx, `SELECT count(*)=1 AND count(*) FILTER
 (WHERE version=1 AND name='0001_init.sql' AND checksum=$1 AND finished_at IS NOT NULL)=1
 FROM cask_migrations`, v010Checksum).Scan(&original); err != nil {
			return err
		}
		if !original {
			return fmt.Errorf("atoll: expected only the completed v0.1.0 migration: %w", cask.ErrChecksum)
		}
		var bound, active bool
		if err := tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT FROM controller_binding WHERE singleton AND backend=$1 AND revision=$2),
 EXISTS(SELECT FROM leases WHERE actual IS DISTINCT FROM 'gone' OR desired IS DISTINCT FROM 'gone')`, backend, revision).Scan(&bound, &active); err != nil {
			return err
		}
		if !bound || active {
			return errors.New("atoll: verify the old binding and drain every v0.1.0 lease on its original backend")
		}
		if _, err := tx.ExecContext(ctx, archiveV010); err != nil {
			return err
		}
		if err := installBaseline(ctx, db); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, protectV010); err != nil {
			return err
		}
		operator, err := db.Get[string](ctx, "SELECT session_user::text")
		if err != nil {
			return err
		}
		audit, err := newAudit(db)
		if err != nil {
			return err
		}
		return (&Service{audit: audit}).record(ctx, operator, "schema.upgrade", "schema", "v0.1.0", map[string]any{
			"evidence": evidence, "checksum": v010Checksum, "revision": revision,
		})
	})
}

// cask.Migrate owns its transactions. Here the archive, actual DDL and
// migration receipts must commit together. Leave later releases to Migrate.
func installBaseline(ctx context.Context, db *cask.DB) error {
	schema, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	files, err := cask.Migrations(schema)
	if err != nil {
		return err
	}
	tx := db.TxOf(ctx)
	for i := range 5 {
		if i >= len(files) || files[i].Version != int64(i+1) || files[i].NoTx {
			return errors.New("atoll: expected transactional migrations 0001 through 0005")
		}
		m := files[i]
		data, err := fs.ReadFile(schema, m.Name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(data)); err != nil {
			return fmt.Errorf("%s: %w", m.Name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO cask_migrations(version,name,checksum,started_at,finished_at)
 VALUES ($1,$2,$3,transaction_timestamp(),clock_timestamp())`, m.Version, m.Name, m.Checksum); err != nil {
			return err
		}
	}
	return nil
}

// Renaming keeps every field, grant, index and foreign key. The original
// migration receipt belongs to the archive and is never rewritten.
const archiveV010 = `
ALTER TABLE leases RENAME TO v010_leases;
ALTER INDEX leases_pkey RENAME TO v010_leases_pkey;
ALTER INDEX leases_tenant_actor_request_key RENAME TO v010_leases_tenant_actor_request_key;
ALTER INDEX active_leases RENAME TO v010_active_leases;
ALTER TABLE controller_binding RENAME TO v010_controller_binding;
ALTER INDEX controller_binding_pkey RENAME TO v010_controller_binding_pkey;
ALTER TABLE lease_resolutions RENAME TO v010_lease_resolutions;
ALTER INDEX lease_resolutions_pkey RENAME TO v010_lease_resolutions_pkey;
ALTER TABLE cask_migrations RENAME TO v010_cask_migrations;
ALTER INDEX cask_migrations_pkey RENAME TO v010_cask_migrations_pkey;
CREATE TABLE cask_migrations (LIKE v010_cask_migrations INCLUDING ALL);`

// Only an upgraded database needs the extra lookup. Guard the write itself
// even if a controller predating this upgrade command is started later.
const protectV010 = `
CREATE FUNCTION v010_read_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'atoll: % is an archive', TG_TABLE_NAME;
END
$$;
CREATE TRIGGER read_only BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON v010_leases
    FOR EACH STATEMENT EXECUTE FUNCTION v010_read_only();
CREATE TRIGGER read_only BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON v010_controller_binding
    FOR EACH STATEMENT EXECUTE FUNCTION v010_read_only();
CREATE TRIGGER read_only BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON v010_lease_resolutions
    FOR EACH STATEMENT EXECUTE FUNCTION v010_read_only();
CREATE TRIGGER read_only BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON v010_cask_migrations
    FOR EACH STATEMENT EXECUTE FUNCTION v010_read_only();

CREATE FUNCTION v010_check_request() RETURNS trigger LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    IF EXISTS (SELECT FROM v010_leases WHERE tenant=NEW.tenant AND actor=NEW.actor AND request=NEW.request) THEN
        RAISE EXCEPTION 'atoll: archived lease request' USING ERRCODE = 'AT010';
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER v010_check_request BEFORE INSERT OR UPDATE OF tenant,actor,request ON leases
    FOR EACH ROW EXECUTE FUNCTION v010_check_request();`
