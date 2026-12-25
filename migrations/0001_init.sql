-- A template names what a sandbox runs. Its versions never change; current is
-- the one new leases take, none after it was revoked.
CREATE TABLE templates (
    name text PRIMARY KEY,
    current integer,
    disabled boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE template_versions (
    template text NOT NULL REFERENCES templates(name),
    version integer NOT NULL CHECK (version > 0),
    image text NOT NULL CHECK (image ~ '@sha256:[0-9a-f]{64}$'),
    cpu integer NOT NULL CHECK (cpu > 0),
    memory_mib integer NOT NULL CHECK (memory_mib > 0),
    disk_mib integer NOT NULL CHECK (disk_mib >= 0),
    default_ttl_seconds bigint NOT NULL CHECK (default_ttl_seconds > 0),
    max_ttl_seconds bigint NOT NULL CHECK (max_ttl_seconds BETWEEN default_ttl_seconds AND 86400),
    public boolean NOT NULL,
    domains jsonb NOT NULL,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    PRIMARY KEY (template, version)
);
-- Who may use a template: everyone of an app, or its members of one
-- organization. Without a row, nobody.
CREATE TABLE template_access (
    template text NOT NULL REFERENCES templates(name),
    app_id text NOT NULL,
    organization_id text NOT NULL DEFAULT '',
    PRIMARY KEY (template, app_id, organization_id)
);

CREATE TABLE leases (
    id uuid PRIMARY KEY,
    tenant text NOT NULL,
    actor text NOT NULL,
    request text NOT NULL,
    input_hash text NOT NULL,
    template text NOT NULL,
    version integer NOT NULL,
    cpu integer NOT NULL,
    memory_mib integer NOT NULL,
    disk_mib integer NOT NULL,
    -- env is cleared once the sandbox is asked for.
    env jsonb NOT NULL DEFAULT '{}',
    desired text NOT NULL CHECK (desired IN ('running','gone')),
    actual text NOT NULL CHECK (actual IN ('queued','uncertain','starting','running','failed','gone')),
    end_reason text NOT NULL DEFAULT '',
    backend text NOT NULL,
    external_id text NOT NULL DEFAULT '',
    expires timestamptz NOT NULL,
    max_expires timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    dispatched_at timestamptz,
    started_at timestamptz,
    ended_at timestamptz,
    last_used_at timestamptz,
    -- checks counts lookups that settled nothing since the last one that did,
    -- and absent those in a row that found no sandbox.
    checks integer NOT NULL DEFAULT 0,
    absent integer NOT NULL DEFAULT 0,
    checked_at timestamptz,
    retry_at timestamptz,
    failure text NOT NULL DEFAULT '',
    generation bigint NOT NULL DEFAULT 0,
    result text NOT NULL DEFAULT '',
    UNIQUE (tenant, actor, request),
    FOREIGN KEY (template, version) REFERENCES template_versions(template, version)
);
CREATE INDEX active_leases ON leases (tenant, expires) WHERE actual <> 'gone';
CREATE INDEX leases_of_version ON leases (template, version) WHERE actual <> 'gone';

-- A command of a sandbox. What it runs and prints is never stored: input_hash
-- tells a replayed request from another one under the same key.
CREATE TABLE commands (
    id uuid PRIMARY KEY,
    lease_id uuid NOT NULL REFERENCES leases(id),
    request text NOT NULL,
    input_hash text NOT NULL,
    state text NOT NULL CHECK (state IN ('starting','running','succeeded','failed','timed_out','canceled','unknown')),
    reason text NOT NULL DEFAULT '',
    external_id text NOT NULL DEFAULT '',
    timeout_seconds bigint NOT NULL CHECK (timeout_seconds > 0),
    exit_code integer,
    cancel_reason text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    started_at timestamptz,
    finished_at timestamptz,
    UNIQUE (lease_id, request)
);
CREATE INDEX open_commands ON commands (lease_id) WHERE state IN ('starting','running','unknown');

-- The limits of a tenant that differ from the configured ones.
CREATE TABLE quotas (
    tenant text PRIMARY KEY,
    leases integer NOT NULL CHECK (leases >= 0),
    cpu integer NOT NULL CHECK (cpu >= 0),
    memory_mib integer NOT NULL CHECK (memory_mib >= 0),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- The users and machines whom Ward deleted, for good. Their leases ended, and
-- no other is admitted, whatever token they still hold.
CREATE TABLE deleted_callers (
    app_id text NOT NULL,
    id text NOT NULL,
    deleted_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, id)
);

CREATE TABLE controller_binding (
    singleton boolean PRIMARY KEY CHECK (singleton),
    backend text NOT NULL
);

-- What `atoll verify` found on a backend. The latest row for the backend, its
-- version and the denied networks decides whether leases are admitted.
CREATE TABLE verifications (
    id uuid PRIMARY KEY,
    backend text NOT NULL,
    backend_version text NOT NULL,
    denied_hash text NOT NULL,
    network boolean NOT NULL,
    peers boolean NOT NULL,
    resources boolean NOT NULL,
    disk boolean NOT NULL,
    checks jsonb NOT NULL,
    operator text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX verifications_latest ON verifications (backend, created_at DESC);

-- The free space that a sandbox of atoll's own last saw.
CREATE TABLE disk_readings (
    backend text PRIMARY KEY,
    free_mib bigint NOT NULL,
    total_mib bigint NOT NULL,
    read_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE lease_resolutions (
    lease_id uuid PRIMARY KEY REFERENCES leases(id),
    operator_id text NOT NULL,
    evidence_ref text NOT NULL,
    checks integer NOT NULL,
    resolved_at timestamptz NOT NULL DEFAULT now()
);

-- The audit trail of github.com/luminyra/wake.
CREATE TABLE wake_events (
	id uuid PRIMARY KEY,
	stream text NOT NULL,
	seq bigint NOT NULL DEFAULT 0,
	occurred_at timestamptz NOT NULL,
	recorded_at timestamptz NOT NULL,
	actor_kind text NOT NULL,
	actor_id text NOT NULL,
	on_behalf_of_kind text NOT NULL DEFAULT '',
	on_behalf_of_id text NOT NULL DEFAULT '',
	action text NOT NULL,
	resource_type text NOT NULL,
	resource_id text NOT NULL DEFAULT '',
	parent_type text NOT NULL DEFAULT '',
	parent_id text NOT NULL DEFAULT '',
	outcome text NOT NULL,
	reason text NOT NULL DEFAULT '',
	request_id text NOT NULL DEFAULT '',
	trace_id text NOT NULL DEFAULT '',
	client_ip text NOT NULL DEFAULT '',
	user_agent text NOT NULL DEFAULT '',
	attrs json NOT NULL DEFAULT '{}',
	prev_hash text NOT NULL DEFAULT '',
	hash text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX wake_events_chain ON wake_events (stream, seq) WHERE seq > 0;
CREATE INDEX wake_events_stream ON wake_events (stream, occurred_at, id);
CREATE INDEX wake_events_time ON wake_events (occurred_at, id);
CREATE INDEX wake_events_actor ON wake_events (actor_id, occurred_at, id);
CREATE INDEX wake_events_resource ON wake_events (resource_type, resource_id, occurred_at, id);
CREATE INDEX wake_events_request ON wake_events (request_id) WHERE request_id <> '';
CREATE INDEX wake_events_trace ON wake_events (trace_id) WHERE trace_id <> '';
CREATE TABLE wake_events_heads (
	stream text PRIMARY KEY,
	seq bigint NOT NULL,
	hash text NOT NULL,
	purged_seq bigint NOT NULL DEFAULT 0,
	purged_hash text NOT NULL DEFAULT ''
);
CREATE FUNCTION wake_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'wake: % is append-only', TG_TABLE_NAME;
END
$$;
CREATE TRIGGER wake_events_append_only BEFORE UPDATE ON wake_events
	FOR EACH ROW EXECUTE FUNCTION wake_events_append_only();
