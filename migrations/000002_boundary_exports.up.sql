CREATE TABLE IF NOT EXISTS boundary_exports (
    id           BIGSERIAL PRIMARY KEY,
    scope        VARCHAR(120) NOT NULL,
    object_key   TEXT NOT NULL UNIQUE,
    content_type VARCHAR(100) NOT NULL DEFAULT 'application/geo+json',
    size_bytes   BIGINT NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS boundary_exports_created_at_idx ON boundary_exports (created_at DESC);
