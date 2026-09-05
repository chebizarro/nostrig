CREATE TABLE logical_observations (
    logical_key TEXT PRIMARY KEY NOT NULL,
    revision TEXT NOT NULL,
    observation_json BLOB NOT NULL,
    planned INTEGER NOT NULL DEFAULT 0 CHECK (planned IN (0,1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE source_origin_links (
    source_binding TEXT NOT NULL,
    external_id TEXT NOT NULL,
    revision TEXT NOT NULL,
    logical_key TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (source_binding, external_id, revision),
    FOREIGN KEY (logical_key) REFERENCES logical_observations(logical_key) ON DELETE RESTRICT
) STRICT;

CREATE INDEX logical_observations_pending ON logical_observations(planned, updated_at, logical_key);
CREATE INDEX source_origin_links_logical ON source_origin_links(logical_key);
