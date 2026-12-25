-- How many sandboxes of a version may run in advance.
ALTER TABLE template_versions ADD COLUMN warm integer NOT NULL DEFAULT 0 CHECK (warm >= 0);

-- How many do follows from the latest leases of its template.
CREATE INDEX leases_of_template ON leases (template, created_at);
