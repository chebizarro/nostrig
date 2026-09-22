-- PostgreSQL mirror of 0001_corpus_and_coverage.sql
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

CREATE TABLE valid_events (
    event_id TEXT COLLATE "C" PRIMARY KEY,
    kind BIGINT NOT NULL,
    pubkey TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    repository TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    operation_selector TEXT COLLATE "C" NOT NULL DEFAULT '',
    raw BYTEA NOT NULL,
    raw_digest TEXT COLLATE "C" NOT NULL,
    encoding TEXT COLLATE "C" NOT NULL CHECK (encoding IN ('exact_relay_wire', 'canonical_nostr_json')),
    input_sequence BIGINT NOT NULL UNIQUE,
    first_seen_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    CHECK (length(event_id) > 0),
    CHECK (length(raw_digest) = 64)
);
CREATE INDEX valid_events_task_replay_idx
    ON valid_events(repository, task_id, created_at, event_id);
CREATE INDEX valid_events_kind_selector_idx
    ON valid_events(repository, kind, operation_selector);

CREATE TABLE rejected_inputs (
    raw_digest TEXT COLLATE "C" PRIMARY KEY,
    raw BYTEA,
    raw_prefix BYTEA,
    raw_length BIGINT NOT NULL,
    truncated BIGINT NOT NULL CHECK (truncated IN (0, 1)),
    claimed_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    reject_stage TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL,
    encoding TEXT COLLATE "C" NOT NULL CHECK (encoding IN ('exact_relay_wire', 'canonical_nostr_json')),
    first_seen_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    CHECK (length(raw_digest) = 64),
    CHECK (truncated = 1 OR raw IS NOT NULL)
);
CREATE INDEX rejected_inputs_claimed_id_idx ON rejected_inputs(claimed_id);

CREATE TABLE event_relay_observations (
    event_id TEXT COLLATE "C" NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    relay_url TEXT COLLATE "C" NOT NULL,
    raw_digest TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    first_seen_ns BIGINT NOT NULL,
    last_seen_ns BIGINT NOT NULL,
    observation_count BIGINT NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (event_id, relay_url, raw_digest)
);
CREATE INDEX event_observations_relay_scan_idx
    ON event_relay_observations(relay_url, scan_generation);

CREATE TABLE rejected_relay_observations (
    raw_digest TEXT COLLATE "C" NOT NULL REFERENCES rejected_inputs(raw_digest) ON DELETE RESTRICT,
    relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    first_seen_ns BIGINT NOT NULL,
    last_seen_ns BIGINT NOT NULL,
    observation_count BIGINT NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (raw_digest, relay_url)
);
CREATE INDEX rejected_observations_relay_scan_idx
    ON rejected_relay_observations(relay_url, scan_generation);

CREATE TABLE authorization_evidence (
    event_id TEXT COLLATE "C" NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    attempt_sequence BIGINT NOT NULL,
    resolution TEXT COLLATE "C" NOT NULL CHECK (resolution IN ('allowed', 'denied', 'unresolved')),
    decision_digest TEXT COLLATE "C" NOT NULL,
    capability_reference TEXT COLLATE "C" NOT NULL DEFAULT '',
    policy_revision TEXT COLLATE "C" NOT NULL DEFAULT '',
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    effective BIGINT NOT NULL CHECK (effective IN (0, 1)),
    decided_at_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (event_id, attempt_sequence),
    CHECK (length(decision_digest) = 64)
);
CREATE UNIQUE INDEX authorization_one_effective_idx
    ON authorization_evidence(event_id) WHERE effective = 1;

CREATE TABLE event_quarantine (
    event_id TEXT COLLATE "C" PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    reason TEXT COLLATE "C" NOT NULL,
    attempt_count BIGINT NOT NULL,
    retry_after_ns BIGINT NOT NULL,
    updated_at_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL
);
CREATE INDEX event_quarantine_retry_idx ON event_quarantine(retry_after_ns, event_id);

CREATE TABLE relay_cursors (
    repository TEXT COLLATE "C" NOT NULL,
    relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    boundary_second BIGINT NOT NULL,
    boundary_ids_json BYTEA NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    lower_bound BIGINT NOT NULL,
    upper_bound BIGINT NOT NULL,
    last_success_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);

CREATE TABLE coverage (
    repository TEXT COLLATE "C" NOT NULL,
    relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    network_state TEXT COLLATE "C" NOT NULL CHECK (network_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    semantic_state TEXT COLLATE "C" NOT NULL CHECK (semantic_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    scan_generation TEXT COLLATE "C" NOT NULL,
    lower_bound BIGINT NOT NULL,
    upper_bound BIGINT NOT NULL,
    observed_at_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
CREATE INDEX coverage_repository_relay_idx ON coverage(repository, relay_url, stream);

CREATE TABLE coverage_gaps (
    gap_id TEXT COLLATE "C" PRIMARY KEY,
    repository TEXT COLLATE "C" NOT NULL,
    relay_url TEXT COLLATE "C" NOT NULL,
    stream TEXT COLLATE "C" NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL,
    details_json BYTEA NOT NULL,
    scan_generation TEXT COLLATE "C" NOT NULL,
    opened_at_ns BIGINT NOT NULL,
    closed_at_ns BIGINT,
    record_json BYTEA NOT NULL
);
CREATE INDEX coverage_open_gaps_idx
    ON coverage_gaps(repository, relay_url, stream, opened_at_ns, gap_id)
    WHERE closed_at_ns IS NULL;
