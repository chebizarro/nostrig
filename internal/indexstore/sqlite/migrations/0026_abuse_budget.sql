-- Abuse budget projections are disposable; the retained signed budget events
-- remain authoritative and rebuild recreates these rows. The token buckets that
-- SPEND against these ceilings are deliberately not here: a bucket is local
-- operational state about this machine's recent activity, not a projection of
-- anything signed, and putting it in a generation-scoped table would make a
-- rebuild silently refund it.
CREATE TABLE abuse_budget_revisions (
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
CREATE INDEX abuse_budget_revision_order_idx ON abuse_budget_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE abuse_budget_projections (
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
