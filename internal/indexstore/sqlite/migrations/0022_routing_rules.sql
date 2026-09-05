-- Routing-rule projections are disposable; retained signed events remain
-- authoritative and rebuild recreates these rows.
CREATE TABLE routing_rule_revisions (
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
CREATE INDEX routing_rule_revision_order_idx ON routing_rule_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE routing_rule_projections (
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
