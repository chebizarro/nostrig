-- Conversation origin policy and request-link projections are disposable;
-- retained signed events remain authoritative and rebuild recreates these rows.
CREATE TABLE conversation_origin_revisions (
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
CREATE INDEX conversation_origin_revision_order_idx ON conversation_origin_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE conversation_origin_projections (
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

CREATE TABLE conversation_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    target_kind TEXT NOT NULL CHECK (target_kind IN ('task','intake')),
    target TEXT NOT NULL,
    frontier_digest TEXT NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository,generation_id,target_kind,target),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);
CREATE INDEX conversation_projection_target_idx ON conversation_projections(repository,generation_id,target_kind,target);
