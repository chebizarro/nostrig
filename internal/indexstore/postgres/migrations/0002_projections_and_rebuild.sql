-- PostgreSQL mirror of 0002_projections_and_rebuild.sql
--
-- Hand-maintained in lockstep with the SQLite migration of the same version.
-- TestMigrationDialectParity (internal/indexstore) fails the build if the two
-- diverge by anything other than the dialect deltas below. The two sets must
-- always have the same count, because a store's
-- schema version is the number of its migrations and both backends must report
-- the same one.
--
-- Dialect deltas, and only these:
--   BLOB    -> BYTEA
--   INTEGER -> BIGINT          (0/1 flag columns stay integral, so the two
--                               schemas stay structurally identical and one SQL
--                               corpus serves both)
--   TEXT    -> TEXT COLLATE "C"
--
-- The collation is load-bearing. Ordering is part of this store's contract --
-- replay order, cursor paging, and digest inputs are all "ORDER BY text" -- and
-- SQLite compares TEXT bytewise. A PostgreSQL database created with a glibc
-- locale such as en_US.utf8 would order those same columns differently and
-- produce a different, still self-consistent, projection. Pinning the column
-- collation makes byte-identical projections a property of the schema rather
-- than of how the operator happened to run initdb.

CREATE TABLE repository_generations (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    status TEXT COLLATE "C" NOT NULL CHECK (status IN ('staging', 'active', 'failed')),
    rebuild_mode TEXT COLLATE "C" NOT NULL CHECK (rebuild_mode IN ('full_history', 'exact_checkpoint_basis', 'checkpoint_only', 'auto')),
    input_set_digest TEXT COLLATE "C" NOT NULL,
    started_at_ns BIGINT NOT NULL,
    completed_at_ns BIGINT,
    failure_reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    comparison_json BYTEA,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id)
);

CREATE TABLE active_generations (
    repository TEXT COLLATE "C" PRIMARY KEY,
    generation_id TEXT COLLATE "C" NOT NULL,
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE RESTRICT
);

CREATE TABLE event_generation_dispositions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    task_id TEXT COLLATE "C" NOT NULL,
    disposition TEXT COLLATE "C" NOT NULL CHECK (disposition IN ('applied', 'pending_parent', 'authorization_pending', 'checkpoint_selected', 'checkpoint_retained', 'rejected_authorization', 'rejected_materializer')),
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    applied_at_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX dispositions_task_idx
    ON event_generation_dispositions(repository, generation_id, task_id, event_id);

CREATE TABLE checkpoint_candidates (
    event_id TEXT COLLATE "C" PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    repository TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    checkpoint_digest TEXT COLLATE "C" NOT NULL,
    seed_quality TEXT COLLATE "C" NOT NULL CHECK (seed_quality IN ('exact_basis', 'checkpoint_only')),
    replay_basis_digest TEXT COLLATE "C" NOT NULL DEFAULT '',
    protocol_version TEXT COLLATE "C" NOT NULL,
    materializer_version TEXT COLLATE "C" NOT NULL,
    compatibility_revision TEXT COLLATE "C" NOT NULL,
    selection_reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    record_json BYTEA NOT NULL
);
CREATE INDEX checkpoint_candidates_task_idx
    ON checkpoint_candidates(repository, task_id, seed_quality, created_at, event_id);

CREATE TABLE checkpoint_replay_bases (
    checkpoint_event_id TEXT COLLATE "C" PRIMARY KEY
        REFERENCES checkpoint_candidates(event_id) ON DELETE CASCADE,
    replay_basis_json BYTEA NOT NULL,
    replay_basis_digest TEXT COLLATE "C" NOT NULL,
    provenance TEXT COLLATE "C" NOT NULL CHECK (provenance = 'exact_basis')
);

CREATE TABLE task_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    checkpoint_json BYTEA NOT NULL,
    snapshot_digest TEXT COLLATE "C" NOT NULL,
    replay_basis_json BYTEA,
    replay_basis_digest TEXT COLLATE "C" NOT NULL,
    frontier_digest TEXT COLLATE "C" NOT NULL,
    conflicts_digest TEXT COLLATE "C" NOT NULL,
    dependencies_digest TEXT COLLATE "C" NOT NULL,
    pending_digest TEXT COLLATE "C" NOT NULL,
    pending_count BIGINT NOT NULL CHECK (pending_count >= 0),
    state_completeness TEXT COLLATE "C" NOT NULL CHECK (state_completeness IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    missing_seed_provenance BIGINT NOT NULL CHECK (missing_seed_provenance IN (0, 1)),
    protocol_version TEXT COLLATE "C" NOT NULL,
    materializer_version TEXT COLLATE "C" NOT NULL,
    projection_revision TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX task_projections_revision_idx
    ON task_projections(repository, generation_id, projection_revision);

CREATE TABLE frontier_members (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, event_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);

CREATE TABLE task_conflicts (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    sort_key TEXT COLLATE "C" NOT NULL,
    conflict_kind TEXT COLLATE "C" NOT NULL,
    field_name TEXT COLLATE "C" NOT NULL,
    element_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    winner_event_id TEXT COLLATE "C" NOT NULL,
    loser_event_id TEXT COLLATE "C" NOT NULL,
    conflict_json BYTEA NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, sort_key),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);

CREATE TABLE task_dependencies (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    source_task_id TEXT COLLATE "C" NOT NULL,
    edge_id TEXT COLLATE "C" NOT NULL,
    target_task_id TEXT COLLATE "C" NOT NULL,
    dependency_type TEXT COLLATE "C" NOT NULL,
    edge_json BYTEA NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, source_task_id, edge_id),
    FOREIGN KEY (repository, generation_id, source_task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_dependencies_forward_idx
    ON task_dependencies(repository, generation_id, source_task_id, edge_id);
CREATE INDEX task_dependencies_reverse_idx
    ON task_dependencies(repository, generation_id, target_task_id, source_task_id, edge_id);

CREATE TABLE pending_operations (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX pending_operations_task_idx
    ON pending_operations(repository, generation_id, task_id, event_id);

CREATE TABLE pending_missing_parents (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    child_event_id TEXT COLLATE "C" NOT NULL,
    parent_event_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, child_event_id, parent_event_id),
    FOREIGN KEY (repository, generation_id, child_event_id)
        REFERENCES pending_operations(repository, generation_id, event_id) ON DELETE CASCADE
);

CREATE TABLE rebuild_runs (
    run_id TEXT COLLATE "C" PRIMARY KEY,
    repository TEXT COLLATE "C" NOT NULL,
    staging_generation TEXT COLLATE "C" NOT NULL,
    source_mode TEXT COLLATE "C" NOT NULL,
    input_watermark BIGINT NOT NULL,
    input_set_digest TEXT COLLATE "C" NOT NULL,
    status TEXT COLLATE "C" NOT NULL,
    started_at_ns BIGINT NOT NULL,
    completed_at_ns BIGINT,
    comparison_json BYTEA,
    FOREIGN KEY (repository, staging_generation)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
