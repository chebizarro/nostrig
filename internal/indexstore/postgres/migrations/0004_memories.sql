-- PostgreSQL mirror of 0004_memories.sql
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

ALTER TABLE valid_events ADD COLUMN memory_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE valid_events ADD COLUMN entity_type TEXT COLLATE "C" NOT NULL DEFAULT '';
CREATE INDEX valid_events_memory_replay_idx
    ON valid_events(repository, memory_id, created_at, event_id);
CREATE INDEX valid_events_entity_replay_idx
    ON valid_events(repository, entity_type, created_at, event_id);
ALTER TABLE event_generation_dispositions ADD COLUMN memory_id TEXT COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE event_relay_observations_v4 (
    event_id TEXT COLLATE "C" NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    relay_url TEXT COLLATE "C" NOT NULL,
    raw_digest TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    first_seen_ns BIGINT NOT NULL,
    last_seen_ns BIGINT NOT NULL,
    observation_count BIGINT NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (event_id, relay_url, raw_digest)
);
INSERT INTO event_relay_observations_v4 SELECT * FROM event_relay_observations;
DROP TABLE event_relay_observations;
ALTER TABLE event_relay_observations_v4 RENAME TO event_relay_observations;
CREATE INDEX event_observations_relay_scan_idx ON event_relay_observations(relay_url, scan_generation);

CREATE TABLE rejected_relay_observations_v4 (
    raw_digest TEXT COLLATE "C" NOT NULL REFERENCES rejected_inputs(raw_digest) ON DELETE RESTRICT,
    relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    first_seen_ns BIGINT NOT NULL,
    last_seen_ns BIGINT NOT NULL,
    observation_count BIGINT NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (raw_digest, relay_url)
);
INSERT INTO rejected_relay_observations_v4 SELECT * FROM rejected_relay_observations;
DROP TABLE rejected_relay_observations;
ALTER TABLE rejected_relay_observations_v4 RENAME TO rejected_relay_observations;
CREATE INDEX rejected_observations_relay_scan_idx ON rejected_relay_observations(relay_url, scan_generation);

CREATE TABLE relay_cursors_v4 (
    repository TEXT COLLATE "C" NOT NULL, relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT COLLATE "C" NOT NULL, boundary_second BIGINT NOT NULL,
    boundary_ids_json BYTEA NOT NULL, scan_generation TEXT COLLATE "C" NOT NULL,
    lower_bound BIGINT NOT NULL, upper_bound BIGINT NOT NULL,
    last_success_ns BIGINT NOT NULL, record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
INSERT INTO relay_cursors_v4 SELECT * FROM relay_cursors;
DROP TABLE relay_cursors;
ALTER TABLE relay_cursors_v4 RENAME TO relay_cursors;

CREATE TABLE coverage_v4 (
    repository TEXT COLLATE "C" NOT NULL, relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    network_state TEXT COLLATE "C" NOT NULL CHECK (network_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    semantic_state TEXT COLLATE "C" NOT NULL CHECK (semantic_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    reason TEXT COLLATE "C" NOT NULL DEFAULT '', scan_generation TEXT COLLATE "C" NOT NULL,
    lower_bound BIGINT NOT NULL, upper_bound BIGINT NOT NULL,
    observed_at_ns BIGINT NOT NULL, record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
INSERT INTO coverage_v4 SELECT * FROM coverage;
DROP TABLE coverage;
ALTER TABLE coverage_v4 RENAME TO coverage;
CREATE INDEX coverage_repository_relay_idx ON coverage(repository, relay_url, stream);

CREATE TABLE coverage_gaps_v4 (
    gap_id TEXT COLLATE "C" PRIMARY KEY, repository TEXT COLLATE "C" NOT NULL, relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints', 'entities')),
    filter_digest TEXT COLLATE "C" NOT NULL, reason TEXT COLLATE "C" NOT NULL, details_json BYTEA NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL, opened_at_ns BIGINT NOT NULL,
    closed_at_ns BIGINT, record_json BYTEA NOT NULL
);
INSERT INTO coverage_gaps_v4 SELECT * FROM coverage_gaps;
DROP TABLE coverage_gaps;
ALTER TABLE coverage_gaps_v4 RENAME TO coverage_gaps;
CREATE INDEX coverage_open_gaps_idx
    ON coverage_gaps(repository, relay_url, stream, opened_at_ns, gap_id)
    WHERE closed_at_ns IS NULL;

CREATE TABLE memory_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    memory_id TEXT COLLATE "C" NOT NULL,
    memory_key TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    scope_ref TEXT COLLATE "C" NOT NULL DEFAULT '',
    owner TEXT COLLATE "C" NOT NULL,
    title TEXT COLLATE "C" NOT NULL DEFAULT '',
    body TEXT COLLATE "C" NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    winner_event_id TEXT COLLATE "C" NOT NULL,
    deleted BIGINT NOT NULL CHECK (deleted IN (0, 1)),
    expires_at BIGINT,
    sensitivity TEXT COLLATE "C" NOT NULL DEFAULT '',
    snapshot_json BYTEA NOT NULL,
    snapshot_digest TEXT COLLATE "C" NOT NULL,
    replay_basis_json BYTEA,
    replay_basis_digest TEXT COLLATE "C" NOT NULL,
    frontier_json BYTEA NOT NULL,
    frontier_digest TEXT COLLATE "C" NOT NULL,
    pending_digest TEXT COLLATE "C" NOT NULL,
    state_completeness TEXT COLLATE "C" NOT NULL CHECK (state_completeness IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    missing_seed_provenance BIGINT NOT NULL CHECK (missing_seed_provenance IN (0, 1)),
    normalized_search_text TEXT COLLATE "C" NOT NULL,
    projection_digest TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id),
    FOREIGN KEY (repository, generation_id) REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE,
    UNIQUE (repository, generation_id, memory_key, scope, scope_ref, owner)
);
CREATE INDEX memory_projections_query_idx
    ON memory_projections(repository, generation_id, scope, scope_ref, owner, memory_key, memory_id);
CREATE INDEX memory_projections_search_idx
    ON memory_projections(repository, generation_id, normalized_search_text);

CREATE TABLE memory_tags (
    repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, memory_id TEXT COLLATE "C" NOT NULL, tag TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id, tag),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
CREATE INDEX memory_tags_lookup_idx ON memory_tags(repository, generation_id, tag, memory_id);

CREATE TABLE memory_projection_frontier (
    repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, memory_id TEXT COLLATE "C" NOT NULL, event_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id, event_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);

CREATE TABLE memory_pending_operations (
    repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, memory_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL, reason TEXT COLLATE "C" NOT NULL, record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
CREATE TABLE memory_pending_parents (
    repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, child_event_id TEXT COLLATE "C" NOT NULL, parent_event_id TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, child_event_id, parent_event_id),
    FOREIGN KEY (repository, generation_id, child_event_id)
        REFERENCES memory_pending_operations(repository, generation_id, event_id) ON DELETE CASCADE
);

CREATE TABLE memory_snapshot_candidates (
    event_id TEXT COLLATE "C" PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    repository TEXT COLLATE "C" NOT NULL, memory_id TEXT COLLATE "C" NOT NULL, created_at BIGINT NOT NULL, signer TEXT COLLATE "C" NOT NULL,
    snapshot_digest TEXT COLLATE "C" NOT NULL, seed_quality TEXT COLLATE "C" NOT NULL CHECK (seed_quality IN ('exact_basis', 'checkpoint_only')),
    replay_basis_digest TEXT COLLATE "C" NOT NULL DEFAULT '', state_digest TEXT COLLATE "C" NOT NULL,
    frontier_digest TEXT COLLATE "C" NOT NULL, selection_reason TEXT COLLATE "C" NOT NULL DEFAULT '', record_json BYTEA NOT NULL
);
CREATE INDEX memory_snapshot_candidates_memory_idx
    ON memory_snapshot_candidates(repository, memory_id, created_at, event_id);
CREATE TABLE memory_snapshot_replay_bases (
    snapshot_event_id TEXT COLLATE "C" PRIMARY KEY REFERENCES memory_snapshot_candidates(event_id) ON DELETE CASCADE,
    replay_basis_json BYTEA NOT NULL, replay_basis_digest TEXT COLLATE "C" NOT NULL
);

CREATE TABLE memory_derived_metadata (
    repository TEXT COLLATE "C" NOT NULL, generation_id TEXT COLLATE "C" NOT NULL, memory_id TEXT COLLATE "C" NOT NULL,
    embedding_model TEXT COLLATE "C", embedding_version TEXT COLLATE "C", embedding_ref TEXT COLLATE "C",
    source_projection_digest TEXT COLLATE "C" NOT NULL, updated_at_ns BIGINT NOT NULL,
    PRIMARY KEY (repository, generation_id, memory_id),
    FOREIGN KEY (repository, generation_id, memory_id)
        REFERENCES memory_projections(repository, generation_id, memory_id) ON DELETE CASCADE
);
