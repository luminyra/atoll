-- Which credentials the requests of a version's sandboxes get, without their
-- values, which are in atoll's configuration.
ALTER TABLE template_versions ADD COLUMN credentials jsonb NOT NULL DEFAULT '[]';

-- Whether a credential reaches its host alone. Without it, templates that have
-- some admit no leases.
ALTER TABLE verifications ADD COLUMN credentials boolean NOT NULL DEFAULT false;
