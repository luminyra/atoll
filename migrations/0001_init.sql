CREATE TABLE leases (
    id uuid PRIMARY KEY,
    tenant text NOT NULL,
    actor text NOT NULL,
    request text NOT NULL,
    decision text NOT NULL,
    template text NOT NULL,
    desired text NOT NULL,
    actual text NOT NULL,
    external_id text NOT NULL DEFAULT '',
    expires timestamptz NOT NULL,
    generation bigint NOT NULL DEFAULT 0,
    result text NOT NULL DEFAULT '',
    backend text NOT NULL DEFAULT '',
    revision text NOT NULL DEFAULT '',
    checks integer NOT NULL DEFAULT 0,
    checked_at timestamptz,
    retry_at timestamptz,
    failure text NOT NULL DEFAULT '',
    UNIQUE(tenant,actor,request)
);
CREATE INDEX active_leases ON leases(tenant,expires) WHERE actual <> 'gone';
CREATE TABLE controller_binding (
    singleton boolean PRIMARY KEY CHECK (singleton),
    backend text NOT NULL,
    revision text NOT NULL
);
CREATE TABLE lease_resolutions (
    lease_id uuid PRIMARY KEY REFERENCES leases(id),
    operator_id text NOT NULL,
    evidence_ref text NOT NULL,
    checks integer NOT NULL,
    resolved_at timestamptz NOT NULL DEFAULT now()
);
