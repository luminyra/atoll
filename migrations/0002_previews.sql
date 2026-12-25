-- Whether links may lead to programs in the sandboxes of a version.
ALTER TABLE template_versions ADD COLUMN previews boolean NOT NULL DEFAULT false;

-- A link to a port of a sandbox. Its token is not stored, only a hash of it.
CREATE TABLE previews (
    id uuid PRIMARY KEY,
    lease_id uuid NOT NULL REFERENCES leases(id),
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    token_hash text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX previews_of_lease ON previews (lease_id, expires_at);
