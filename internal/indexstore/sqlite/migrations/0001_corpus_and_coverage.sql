CREATE TABLE valid_events (
    event_id TEXT PRIMARY KEY,
    kind INTEGER NOT NULL,
    pubkey TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    repository TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    operation_selector TEXT NOT NULL DEFAULT '',
    raw BLOB NOT NULL,
    raw_digest TEXT NOT NULL,
    encoding TEXT NOT NULL CHECK (encoding IN ('exact_relay_wire', 'canonical_nostr_json')),
    input_sequence INTEGER NOT NULL UNIQUE,
    first_seen_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    CHECK (length(event_id) > 0),
    CHECK (length(raw_digest) = 64)
);
CREATE INDEX valid_events_task_replay_idx
    ON valid_events(repository, task_id, created_at, event_id);
CREATE INDEX valid_events_kind_selector_idx
    ON valid_events(repository, kind, operation_selector);

CREATE TABLE rejected_inputs (
    raw_digest TEXT PRIMARY KEY,
    raw BLOB,
    raw_prefix BLOB,
    raw_length INTEGER NOT NULL,
    truncated INTEGER NOT NULL CHECK (truncated IN (0, 1)),
    claimed_id TEXT NOT NULL DEFAULT '',
    reject_stage TEXT NOT NULL,
    reason TEXT NOT NULL,
    encoding TEXT NOT NULL CHECK (encoding IN ('exact_relay_wire', 'canonical_nostr_json')),
    first_seen_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    CHECK (length(raw_digest) = 64),
    CHECK (truncated = 1 OR raw IS NOT NULL)
);
CREATE INDEX rejected_inputs_claimed_id_idx ON rejected_inputs(claimed_id);

CREATE TABLE event_relay_observations (
    event_id TEXT NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    relay_url TEXT NOT NULL,
    raw_digest TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT NOT NULL,
    scan_generation TEXT NOT NULL,
    first_seen_ns INTEGER NOT NULL,
    last_seen_ns INTEGER NOT NULL,
    observation_count INTEGER NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (event_id, relay_url, raw_digest)
);
CREATE INDEX event_observations_relay_scan_idx
    ON event_relay_observations(relay_url, scan_generation);

CREATE TABLE rejected_relay_observations (
    raw_digest TEXT NOT NULL REFERENCES rejected_inputs(raw_digest) ON DELETE RESTRICT,
    relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT NOT NULL,
    scan_generation TEXT NOT NULL,
    first_seen_ns INTEGER NOT NULL,
    last_seen_ns INTEGER NOT NULL,
    observation_count INTEGER NOT NULL CHECK (observation_count > 0),
    PRIMARY KEY (raw_digest, relay_url)
);
CREATE INDEX rejected_observations_relay_scan_idx
    ON rejected_relay_observations(relay_url, scan_generation);

CREATE TABLE authorization_evidence (
    event_id TEXT NOT NULL REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    attempt_sequence INTEGER NOT NULL,
    resolution TEXT NOT NULL CHECK (resolution IN ('allowed', 'denied', 'unresolved')),
    decision_digest TEXT NOT NULL,
    capability_reference TEXT NOT NULL DEFAULT '',
    policy_revision TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    effective INTEGER NOT NULL CHECK (effective IN (0, 1)),
    decided_at_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (event_id, attempt_sequence),
    CHECK (length(decision_digest) = 64)
);
CREATE UNIQUE INDEX authorization_one_effective_idx
    ON authorization_evidence(event_id) WHERE effective = 1;

CREATE TABLE event_quarantine (
    event_id TEXT PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE RESTRICT,
    reason TEXT NOT NULL,
    attempt_count INTEGER NOT NULL,
    retry_after_ns INTEGER NOT NULL,
    updated_at_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL
);
CREATE INDEX event_quarantine_retry_idx ON event_quarantine(retry_after_ns, event_id);

CREATE TABLE relay_cursors (
    repository TEXT NOT NULL,
    relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT NOT NULL,
    boundary_second INTEGER NOT NULL,
    boundary_ids_json BLOB NOT NULL,
    scan_generation TEXT NOT NULL,
    lower_bound INTEGER NOT NULL,
    upper_bound INTEGER NOT NULL,
    last_success_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);

CREATE TABLE coverage (
    repository TEXT NOT NULL,
    relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT NOT NULL,
    network_state TEXT NOT NULL CHECK (network_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    semantic_state TEXT NOT NULL CHECK (semantic_state IN ('complete', 'stale', 'pending_parents', 'bounded_incomplete')),
    reason TEXT NOT NULL DEFAULT '',
    scan_generation TEXT NOT NULL,
    lower_bound INTEGER NOT NULL,
    upper_bound INTEGER NOT NULL,
    observed_at_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, relay_url, stream, filter_digest)
);
CREATE INDEX coverage_repository_relay_idx ON coverage(repository, relay_url, stream);

CREATE TABLE coverage_gaps (
    gap_id TEXT PRIMARY KEY,
    repository TEXT NOT NULL,
    relay_url TEXT NOT NULL,
    stream TEXT NOT NULL CHECK (stream IN ('operations', 'checkpoints')),
    filter_digest TEXT NOT NULL,
    reason TEXT NOT NULL,
    details_json BLOB NOT NULL,
    scan_generation TEXT NOT NULL,
    opened_at_ns INTEGER NOT NULL,
    closed_at_ns INTEGER,
    record_json BLOB NOT NULL
);
CREATE INDEX coverage_open_gaps_idx
    ON coverage_gaps(repository, relay_url, stream, opened_at_ns, gap_id)
    WHERE closed_at_ns IS NULL;
