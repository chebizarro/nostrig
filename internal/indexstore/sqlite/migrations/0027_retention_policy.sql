-- Retention policy projections are disposable; the retained signed policy
-- events remain authoritative and a rebuild recreates these rows.
--
-- What is NOT here is any record of what a compaction deleted. That is a signed
-- compaction record in the durable operation stream, not a projection: a
-- projection is rebuildable from history, and a statement about history that was
-- destroyed cannot be rebuilt from the history that no longer contains it.
CREATE TABLE retention_policy_revisions (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository,generation_id,event_id),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);
CREATE INDEX retention_policy_revision_order_idx ON retention_policy_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE retention_policy_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository,generation_id),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);
