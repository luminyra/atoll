-- The users and machines whom Ward deleted, for good. Their leases ended, and
-- no other is admitted, whatever token they still hold.
CREATE TABLE deleted_callers (
    app_id text NOT NULL,
    id text NOT NULL,
    deleted_at timestamptz NOT NULL,
    PRIMARY KEY (app_id, id)
);
