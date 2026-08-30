ALTER TABLE valid_events ADD COLUMN memory_id TEXT NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN entity_type TEXT NOT NULL DEFAULT '';
CREATE INDEX valid_events_memory_replay_idx
    ON valid_events(repository, memory_id, created_at, event_id);
CREATE INDEX valid_events_entity_replay_idx
    ON valid_events(repository, entity_type, created_at, event_id);
ALTER TABLE event_generation_dispositions ADD COLUMN memory_id TEXT NOT NULL DEFAULT '';

CREATE TABLE event_relay_observations_v4 (
    event_id TEXT NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    relay_url TEXT NOT NULL,
    raw_digest TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT NOT NULL,
    scan_generation TEXT NOT NULL,
    first_seen_ns INTEGER NOT NULL,
    last_seen_ns INTEGER NOT NULL,
    observation_count INTEGER NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (event_id, relay_url, raw_digest)
);
INSERT INTO event_relay_observations_v4 SELECT * FROM event_relay_observations;
DROP TABLE event_relay_observations;
ALTER TABLE event_relay_observations_v4 RENAME TO event_relay_observations;
CREATE INDEX event_observations_relay_scan_idx ON event_relay_observations(relay_url, scan_generation);

CREATE TABLE rejected_relay_observations_v4 (
    raw_digest TEXT NOT NULL REFERENCES rejected_inputs(raw_digest) ON DELETE RESTRICT,
    relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT NOT NULL,
    scan_generation TEXT NOT NULL,
    first_seen_ns INTEGER NOT NULL,
    last_seen_ns INTEGER NOT NULL,
    observation_count INTEGER NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (raw_digest, relay_url)
);
INSERT INTO rejected_relay_observations_v4 SELECT * FROM rejected_relay_observations;
DROP TABLE rejected_relay_observations;
ALTER TABLE rejected_relay_observations_v4 RENAME TO rejected_relay_observations;
CREATE INDEX rejected_observations_relay_scan_idx ON rejected_relay_observations(relay_url, scan_generation);

CREATE TABLE relay_cursors_v4 (
    repository TEXT NOT NULL, relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT NOT NULL, boundary_second INTEGER NOT NULL,
    boundary_ids_json BLOB NOT NULL, scan_generation TEXT NOT NULL,
    lower_bound INTEGER NOT NULL, upper_bound INTEGER NOT NULL,
    last_success_ns INTEGER NOT NULL, record_json BLOB NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
INSERT INTO relay_cursors_v4 SELECT * FROM relay_cursors;
DROP TABLE relay_cursors;
ALTER TABLE relay_cursors_v4 RENAME TO relay_cursors;

CREATE TABLE coverage_v4 (
    repository TEXT NOT NULL, relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT NOT NULL,
    network_state TEXT NOT NULL CHECK (network_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    semantic_state TEXT NOT NULL CHECK (semantic_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    reason TEXT NOT NULL DEFAULT '', scan_generation TEXT NOT NULL,
    lower_bound INTEGER NOT NULL, upper_bound INTEGER NOT NULL,
    observed_at_ns INTEGER NOT NULL, record_json BLOB NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
INSERT INTO coverage_v4 SELECT * FROM coverage;
DROP TABLE coverage;
ALTER TABLE coverage_v4 RENAME TO coverage;
CREATE INDEX coverage_repository_relay_idx ON coverage(repository, relay_url, stream);

CREATE TABLE coverage_gaps_v4 (
    gap_id TEXT PRIMARY KEY, repository TEXT NOT NULL, relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT NOT NULL, reason TEXT NOT NULL, details_json BLOB NOT NULL,
    scan_generation TEXT NOT NULL, opened_at_ns INTEGER NOT NULL,
    closed_at_ns INTEGER, record_json BLOB NOT NULL
);
INSERT INTO coverage_gaps_v4 SELECT * FROM coverage_gaps;
DROP TABLE coverage_gaps;
ALTER TABLE coverage_gaps_v4 RENAME TO coverage_gaps;
CREATE INDEX coverage_open_gaps_idx
    ON coverage_gaps(repository, relay_url, stream, opened_at_ns, gap_id)
    WHERE closed_at_ns IS NULL;

CREATE TABLE memory_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    memory_id TEXT NOT NULL,
    memory_key TEXT NOT NULL,
    scope TEXT NOT NULL,
    scope_ref TEXT NOT NULL DEFAULT '',
    owner TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    winner_event_id TEXT NOT NULL,
    deleted INTEGER NOT NULL CHECK (deleted IN (0, 1)),
    expires_at INTEGER,
    sensitivity TEXT NOT NULL DEFAULT '',
    snapshot_json BLOB NOT NULL,
    snapshot_digest TEXT NOT NULL,
    replay_basis_json BLOB,
    replay_basis_digest TEXT NOT NULL,
    frontier_json BLOB NOT NULL,
    frontier_digest TEXT NOT NULL,
    pending_digest TEXT NOT NULL,
    state_completeness TEXT NOT NULL CHECK (state_completeness IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    missing_seed_provenance INTEGER NOT NULL CHECK (missing_seed_provenance IN (0, 1)),
    normalized_search_text TEXT NOT NULL,
    projection_digest TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id),
    FOREIGN KEY (repository, generation_id) REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE,
    UNIQUE (repository, generation_id, memory_key, scope, scope_ref, owner)
);
CREATE INDEX memory_projections_query_idx
    ON memory_projections(repository, generation_id, scope, scope_ref, owner, memory_key, memory_id);
CREATE INDEX memory_projections_search_idx
    ON memory_projections(repository, generation_id, normalized_search_text);

CREATE TABLE memory_tags (
    repository TEXT NOT NULL, generation_id TEXT NOT NULL, memory_id TEXT NOT NULL, tag TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id, tag),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
CREATE INDEX memory_tags_lookup_idx ON memory_tags(repository, generation_id, tag, memory_id);

CREATE TABLE memory_projection_frontier (
    repository TEXT NOT NULL, generation_id TEXT NOT NULL, memory_id TEXT NOT NULL, event_id TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id, event_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);

CREATE TABLE memory_pending_operations (
    repository TEXT NOT NULL, generation_id TEXT NOT NULL, memory_id TEXT NOT NULL,
    event_id TEXT NOT NULL, reason TEXT NOT NULL, record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
CREATE TABLE memory_pending_parents (
    repository TEXT NOT NULL, generation_id TEXT NOT NULL, child_event_id TEXT NOT NULL, parent_event_id TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, child_event_id, parent_event_id),
    FOREIGN KEY (repository, generation_id, child_event_id)
        REFERENCES memory_pending_operations(repository, generation_id, event_id) ON DELETE CASCADE
);

CREATE TABLE memory_snapshot_candidates (
    event_id TEXT PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    repository TEXT NOT NULL, memory_id TEXT NOT NULL, created_at INTEGER NOT NULL, signer TEXT NOT NULL,
    snapshot_digest TEXT NOT NULL, seed_quality TEXT NOT NULL CHECK (seed_quality IN ('exact_basis', 'checkpoint_only')),
    replay_basis_digest TEXT NOT NULL DEFAULT '', state_digest TEXT NOT NULL,
    frontier_digest TEXT NOT NULL, selection_reason TEXT NOT NULL DEFAULT '', record_json BLOB NOT NULL
);
CREATE INDEX memory_snapshot_candidates_memory_idx
    ON memory_snapshot_candidates(repository, memory_id, created_at, event_id);
CREATE TABLE memory_snapshot_replay_bases (
    snapshot_event_id TEXT PRIMARY KEY REFERENCES memory_snapshot_candidates(event_id) ON DELETE CASCADE,
    replay_basis_json BLOB NOT NULL, replay_basis_digest TEXT NOT NULL
);

CREATE TABLE memory_derived_metadata (
    repository TEXT NOT NULL, generation_id TEXT NOT NULL, memory_id TEXT NOT NULL,
    embedding_model TEXT, embedding_version TEXT, embedding_ref TEXT,
    source_projection_digest TEXT NOT NULL, updated_at_ns INTEGER NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
