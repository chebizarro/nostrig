-- Customer-directory projections are generation-scoped and disposable. The
-- signed kind-30910 revisions are the authority; rebuild recreates these rows.
CREATE TABLE customer_revisions (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    customer_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    completeness TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX customer_revision_identity_idx
    ON customer_revisions(repository, generation_id, customer_id, created_at, event_id);
CREATE INDEX customer_revision_previous_idx
    ON customer_revisions(repository, generation_id, customer_id, previous_event_id);

CREATE TABLE customer_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    customer_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    name TEXT NOT NULL,
    tier TEXT NOT NULL,
    archived INTEGER NOT NULL DEFAULT 0,
    event_id TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, customer_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX customer_projection_coordinate_idx
    ON customer_projections(repository, generation_id, coordinate);
CREATE INDEX customer_projection_tier_idx
    ON customer_projections(repository, generation_id, tier, archived, name, coordinate);

-- Reverse links are derived from the winning customer revision. There is no
-- independently writable task/intake copy and no persisted visibility-sensitive count.
CREATE TABLE customer_request_links (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    customer_id TEXT NOT NULL,
    customer_coordinate TEXT NOT NULL,
    request_kind TEXT NOT NULL,
    request_ref TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, customer_id, request_kind, request_ref),
    FOREIGN KEY (repository, generation_id, customer_id)
        REFERENCES customer_projections(repository, generation_id, customer_id) ON DELETE CASCADE
);
CREATE INDEX customer_request_reverse_idx
    ON customer_request_links(repository, generation_id, request_kind, request_ref, customer_coordinate);
