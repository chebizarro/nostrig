CREATE TABLE repository_generations (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('staging', 'active', 'failed')),
    rebuild_mode TEXT NOT NULL CHECK (rebuild_mode IN ('full_history', 'exact_checkpoint_basis', 'checkpoint_only', 'auto')),
    input_set_digest TEXT NOT NULL,
    started_at_ns INTEGER NOT NULL,
    completed_at_ns INTEGER,
    failure_reason TEXT NOT NULL DEFAULT '',
    comparison_json BLOB,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id)
);

CREATE TABLE active_generations (
    repository TEXT PRIMARY KEY,
    generation_id TEXT NOT NULL,
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE RESTRICT
);

CREATE TABLE event_generation_dispositions (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    task_id TEXT NOT NULL,
    disposition TEXT NOT NULL CHECK (disposition IN ('applied', 'pending_parent', 'authorization_pending', 'checkpoint_selected', 'checkpoint_retained', 'rejected_authorization', 'rejected_materializer')),
    reason TEXT NOT NULL DEFAULT '',
    applied_at_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX dispositions_task_idx
    ON event_generation_dispositions(repository, generation_id, task_id, event_id);

CREATE TABLE checkpoint_candidates (
    event_id TEXT PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    repository TEXT NOT NULL,
    task_id TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    checkpoint_digest TEXT NOT NULL,
    seed_quality TEXT NOT NULL CHECK (seed_quality IN ('exact_basis', 'checkpoint_only')),
    replay_basis_digest TEXT NOT NULL DEFAULT '',
    protocol_version TEXT NOT NULL,
    materializer_version TEXT NOT NULL,
    compatibility_revision TEXT NOT NULL,
    selection_reason TEXT NOT NULL DEFAULT '',
    record_json BLOB NOT NULL
);
CREATE INDEX checkpoint_candidates_task_idx
    ON checkpoint_candidates(repository, task_id, seed_quality, created_at, event_id);

CREATE TABLE checkpoint_replay_bases (
    checkpoint_event_id TEXT PRIMARY KEY
        REFERENCES checkpoint_candidates(event_id) ON DELETE CASCADE,
    replay_basis_json BLOB NOT NULL,
    replay_basis_digest TEXT NOT NULL,
    provenance TEXT NOT NULL CHECK (provenance = 'exact_basis')
);

CREATE TABLE task_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    checkpoint_json BLOB NOT NULL,
    snapshot_digest TEXT NOT NULL,
    replay_basis_json BLOB,
    replay_basis_digest TEXT NOT NULL,
    frontier_digest TEXT NOT NULL,
    conflicts_digest TEXT NOT NULL,
    dependencies_digest TEXT NOT NULL,
    pending_digest TEXT NOT NULL,
    pending_count INTEGER NOT NULL CHECK (pending_count >= 0),
    state_completeness TEXT NOT NULL CHECK (state_completeness IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    missing_seed_provenance INTEGER NOT NULL CHECK (missing_seed_provenance IN (0, 1)),
    protocol_version TEXT NOT NULL,
    materializer_version TEXT NOT NULL,
    projection_revision TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX task_projections_revision_idx
    ON task_projections(repository, generation_id, projection_revision);

CREATE TABLE frontier_members (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, event_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);

CREATE TABLE task_conflicts (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    sort_key TEXT NOT NULL,
    conflict_kind TEXT NOT NULL,
    field_name TEXT NOT NULL,
    element_id TEXT NOT NULL DEFAULT '',
    winner_event_id TEXT NOT NULL,
    loser_event_id TEXT NOT NULL,
    conflict_json BLOB NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, sort_key),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);

CREATE TABLE task_dependencies (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    source_task_id TEXT NOT NULL,
    edge_id TEXT NOT NULL,
    target_task_id TEXT NOT NULL,
    dependency_type TEXT NOT NULL,
    edge_json BLOB NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, source_task_id, edge_id),
    FOREIGN KEY (repository, generation_id, source_task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_dependencies_forward_idx
    ON task_dependencies(repository, generation_id, source_task_id, edge_id);
CREATE INDEX task_dependencies_reverse_idx
    ON task_dependencies(repository, generation_id, target_task_id, source_task_id, edge_id);

CREATE TABLE pending_operations (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    reason TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX pending_operations_task_idx
    ON pending_operations(repository, generation_id, task_id, event_id);

CREATE TABLE pending_missing_parents (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    child_event_id TEXT NOT NULL,
    parent_event_id TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, child_event_id, parent_event_id),
    FOREIGN KEY (repository, generation_id, child_event_id)
        REFERENCES pending_operations(repository, generation_id, event_id) ON DELETE CASCADE
);

CREATE TABLE rebuild_runs (
    run_id TEXT PRIMARY KEY,
    repository TEXT NOT NULL,
    staging_generation TEXT NOT NULL,
    source_mode TEXT NOT NULL,
    input_watermark INTEGER NOT NULL,
    input_set_digest TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at_ns INTEGER NOT NULL,
    completed_at_ns INTEGER,
    comparison_json BLOB,
    FOREIGN KEY (repository, staging_generation)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
