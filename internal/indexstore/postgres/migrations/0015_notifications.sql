-- PostgreSQL mirror of 0015_notifications.sql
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

-- Notification preferences, inbox state, and delivery projections. Every table
-- is generation-scoped and disposable: all six are re-derived from retained
-- valid events, so this migration performs no raw-data backfill and touches no
-- task, team, grant, workflow, project, cycle, or saved-view table. An existing
-- index gains notification state by rebuilding, not by translation.
--
-- Two consequences of that are worth stating rather than discovering. First, a
-- generation reset discards the coalesced items along with everything else, so
-- already published gift wraps may be re-ingested afterwards -- which is safe
-- precisely because they carry the same idempotency key and coalesce back into
-- one item. Second, nothing here is authoritative: the signed preference,
-- inbox, and delivery events are, and this schema is one disposable way of
-- answering questions about them quickly.
--
-- Revisions and projections are separate for the same reason every other typed
-- entity separates them. The projection answers "what is this now"; the
-- revision table answers "what exactly did the revision somebody pinned look
-- like", which has to stay answerable after the state has moved on.

-- Owner-keyed preferences. The owner is part of the key, as it is for a view
-- intent and for the same reason: every principal's preferences carry the same
-- `d` value, so the replaceable identity is genuinely (author, d). Two owners
-- are two events a relay serves side by side, not two claims on one row.
CREATE TABLE notification_preference_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    enabled BIGINT NOT NULL DEFAULT 0,
    route_count BIGINT NOT NULL DEFAULT 0,
    mute_count BIGINT NOT NULL DEFAULT 0,
    subscription_count BIGINT NOT NULL DEFAULT 0,
    follow_count BIGINT NOT NULL DEFAULT 0,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_preference_revision_identity_idx
    ON notification_preference_revisions(repository, generation_id, owner, created_at, event_id);
CREATE INDEX notification_preference_revision_previous_idx
    ON notification_preference_revisions(repository, generation_id, owner, previous_event_id);

CREATE TABLE notification_preference_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    enabled BIGINT NOT NULL DEFAULT 0,
    route_count BIGINT NOT NULL DEFAULT 0,
    mute_count BIGINT NOT NULL DEFAULT 0,
    subscription_count BIGINT NOT NULL DEFAULT 0,
    follow_count BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, owner),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_preference_projection_event_idx
    ON notification_preference_projections(repository, generation_id, event_id);

-- Sharded inbox state: one row per notification the owner has acted on, plus
-- one cursor row per repository. The bucket is in the key precisely so two
-- devices acting on two different notifications never contend for one row.
CREATE TABLE inbox_state_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    bucket TEXT COLLATE "C" NOT NULL,
    bucket_kind TEXT COLLATE "C" NOT NULL,
    idempotency_key TEXT COLLATE "C" NOT NULL DEFAULT '',
    action TEXT COLLATE "C" NOT NULL,
    read_at BIGINT,
    snoozed_until BIGINT,
    dismissed_at BIGINT,
    cursor_occurred_at BIGINT,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX inbox_state_revision_identity_idx
    ON inbox_state_revisions(repository, generation_id, owner, bucket, created_at, event_id);
CREATE INDEX inbox_state_revision_previous_idx
    ON inbox_state_revisions(repository, generation_id, owner, bucket, previous_event_id);

CREATE TABLE inbox_state_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    bucket TEXT COLLATE "C" NOT NULL,
    bucket_kind TEXT COLLATE "C" NOT NULL,
    idempotency_key TEXT COLLATE "C" NOT NULL DEFAULT '',
    action TEXT COLLATE "C" NOT NULL,
    read_at BIGINT,
    snoozed_until BIGINT,
    dismissed_at BIGINT,
    cursor_occurred_at BIGINT,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, owner, bucket),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX inbox_state_projection_owner_idx
    ON inbox_state_projections(repository, generation_id, owner, bucket_kind, bucket);
CREATE INDEX inbox_state_projection_item_idx
    ON inbox_state_projections(repository, generation_id, owner, idempotency_key);
CREATE INDEX inbox_state_projection_event_idx
    ON inbox_state_projections(repository, generation_id, event_id);

-- One row per signed inner delivery rumor. Revisions never coalesce: two
-- workers delivering one notification are two signed statements and both are
-- kept, because "who told me, and when" is evidence a recipient may need after
-- the fact.
CREATE TABLE notification_delivery_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    recipient TEXT COLLATE "C" NOT NULL,
    idempotency_key TEXT COLLATE "C" NOT NULL,
    wrap_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    worker_identity TEXT COLLATE "C" NOT NULL,
    rule TEXT COLLATE "C" NOT NULL,
    rule_revision TEXT COLLATE "C" NOT NULL,
    channel TEXT COLLATE "C" NOT NULL,
    subject_type TEXT COLLATE "C" NOT NULL,
    subject TEXT COLLATE "C" NOT NULL,
    source_event_id TEXT COLLATE "C" NOT NULL,
    source_created_at BIGINT NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL DEFAULT '',
    policy_event_id TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_delivery_revision_item_idx
    ON notification_delivery_revisions(repository, generation_id, recipient, idempotency_key, created_at, event_id);
CREATE INDEX notification_delivery_revision_wrap_idx
    ON notification_delivery_revisions(repository, generation_id, wrap_event_id);

-- One row per notification in one recipient's inbox, keyed by the idempotency
-- key and nothing else. That key is what makes dual derivation safe: a client
-- that derived a notification for itself and a worker that delivered the same
-- one both resolve here, so the two coalesce into one entry instead of
-- appearing twice. The contributing event IDs live in record_json, sorted, so
-- the projection digest does not depend on arrival order.
--
-- Only received deliveries populate this table today. A client-derived
-- notification coalesces into the same row by the same key; recording one needs
-- a derivation path to record from, so that merge lands with the worker rather
-- than as a column nothing can yet set.
CREATE TABLE notification_items (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    recipient TEXT COLLATE "C" NOT NULL,
    idempotency_key TEXT COLLATE "C" NOT NULL,
    rule TEXT COLLATE "C" NOT NULL,
    rule_revision TEXT COLLATE "C" NOT NULL,
    channel TEXT COLLATE "C" NOT NULL,
    subject_type TEXT COLLATE "C" NOT NULL,
    subject TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    source_type TEXT COLLATE "C" NOT NULL,
    source_event_id TEXT COLLATE "C" NOT NULL,
    occurred_at BIGINT NOT NULL,
    first_seen_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, recipient, idempotency_key),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
-- The listing index is the frozen cursor order: occurred_at, then source event,
-- then rule revision, then channel, then idempotency key. Reading an inbox and
-- paging one are the same traversal.
CREATE INDEX notification_item_cursor_idx
    ON notification_items(repository, generation_id, recipient, occurred_at, source_event_id, rule_revision, channel, idempotency_key);
CREATE INDEX notification_item_rule_idx
    ON notification_items(repository, generation_id, recipient, rule, occurred_at);
CREATE INDEX notification_item_source_idx
    ON notification_items(repository, generation_id, source_event_id);
