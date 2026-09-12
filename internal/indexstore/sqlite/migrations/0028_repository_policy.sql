-- Repository policy projections are disposable; the retained signed policy
-- events remain authoritative and a rebuild recreates these rows.
CREATE TABLE policy_revisions (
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
CREATE INDEX policy_revision_order_idx ON policy_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE policy_projections (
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

-- The revision floor is deliberately NOT generation-scoped and has no foreign
-- key to repository_generations. A rebuild may drop and recreate every
-- projection, but it must not lower the newest policy revision this workspace
-- has accepted: if the newest revision was compacted away, a rebuilt fold would
-- otherwise select an older winner and move "current policy" backwards.
CREATE TABLE policy_revision_floors (
    repository TEXT NOT NULL PRIMARY KEY,
    created_at INTEGER NOT NULL,
    event_id TEXT NOT NULL
);
