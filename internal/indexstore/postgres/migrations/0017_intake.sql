-- PostgreSQL mirror of 0017_intake.sql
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

-- Intake requests, intake configuration, triage decisions, and the folded
-- triage projection. Every table is generation-scoped and disposable: all of
-- them are re-derived from retained valid events, so this migration performs no
-- raw-data backfill and touches no task, team, grant, workflow, project, cycle,
-- saved-view, or notification table. An existing index gains intake state by
-- rebuilding, not by translation.
--
-- Two things are worth stating rather than discovering.
--
-- First, an index that already ran an item-1 binary will hold intake events
-- retained as "unsupported typed entity" -- authorization-pending, never
-- materialized. Ordinary rediscovery does not fix that, because ingest
-- short-circuits on an event it has already seen. Those events are recovered by
-- a generation rebuild, which reads the retained corpus rather than the relay.
--
-- Second, nothing here is authoritative. The signed request, configuration, and
-- triage events are; this schema is one disposable way of answering questions
-- about them quickly. In particular the `disposition` column is a derived
-- conclusion about the policy in force, not a mark burned into a submission: an
-- owner reopening intake re-admits requests that are already stored.

-- The exact repository policy revision one generation derived admission
-- against.
--
-- It is persisted rather than resolved per row because admission must not be
-- able to differ within one generation. Resolving a TTL-cached policy
-- independently for every request would let a cache expiry halfway through a
-- rebuild judge some requests under the old policy and some under the new one,
-- with no corpus change for the rebuild comparison to notice.
CREATE TABLE intake_policy_snapshots (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    settings_digest TEXT COLLATE "C" NOT NULL,
    settings_json BYTEA NOT NULL,
    resolved_at BIGINT NOT NULL,
    PRIMARY KEY (repository, generation_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);

-- One row per retained intake request event.
--
-- The submitter is part of the identity, unlike every other entity family here,
-- and that is the point: this is the one family a non-writer may author, so two
-- submitters deriving the same content id are two requests a relay serves side
-- by side rather than two claims on one row.
--
-- Several revisions share a coordinate whenever a submitter re-signs the same
-- words. They are not merged: created_at drives the SLA clock and the nonce
-- carries the proof of work, so the losing revisions stay retained both as
-- audit and because a triage decision may have pinned one of them. Re-publishing
-- the *same signed event* is idempotent; re-signing the same payload is a new
-- revision that can change event-derived semantics.
CREATE TABLE intake_request_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    submitter TEXT COLLATE "C" NOT NULL,
    intake_id TEXT COLLATE "C" NOT NULL,
    source TEXT COLLATE "C" NOT NULL,
    sla_policy TEXT COLLATE "C" NOT NULL DEFAULT '',
    configuration_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    supersedes_intake TEXT COLLATE "C" NOT NULL DEFAULT '',
    has_proof_of_work BIGINT NOT NULL DEFAULT 0,
    declared_difficulty_bits BIGINT NOT NULL DEFAULT 0,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    canonical_data_digest TEXT COLLATE "C" NOT NULL,
    authorization_evidence_coordinate TEXT COLLATE "C" NOT NULL DEFAULT '',
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    projection_digest TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX intake_request_revision_identity_idx
    ON intake_request_revisions(repository, generation_id, coordinate, created_at, event_id);
CREATE INDEX intake_request_revision_submitter_idx
    ON intake_request_revisions(repository, generation_id, submitter, created_at, event_id);
CREATE INDEX intake_request_revision_supersedes_idx
    ON intake_request_revisions(repository, generation_id, supersedes_intake);

-- One row per retained owner-signed intake configuration event.
--
-- Requests pin the exact revision they read their window from, so this cannot
-- keep only the current replaceable winner: a deadline has to stay answerable
-- after the owner has changed it. There is deliberately no foreign key from a
-- request to a configuration revision -- a request may arrive first, and it must
-- stay pending rather than fail to insert.
CREATE TABLE intake_configuration_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    default_sla_policy TEXT COLLATE "C" NOT NULL DEFAULT '',
    policy_count BIGINT NOT NULL DEFAULT 0,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    canonical_data_digest TEXT COLLATE "C" NOT NULL,
    authorization_evidence_coordinate TEXT COLLATE "C" NOT NULL DEFAULT '',
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    projection_digest TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX intake_configuration_revision_identity_idx
    ON intake_configuration_revisions(repository, generation_id, created_at, event_id);

CREATE TABLE intake_configuration_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    default_sla_policy TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    projection_digest TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);

-- One row per retained triage operation.
--
-- `linked_task` and `merged_into` are denormalized because "what did this task
-- come from" and "what merged into this" are questions a triage view asks
-- constantly, and answering them by decoding every triage event would make the
-- index pointless. `intake_event_id` is indexed for the same reason: pin
-- resolution is the hot path of the fold.
CREATE TABLE intake_decisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    intake TEXT COLLATE "C" NOT NULL,
    intake_event_id TEXT COLLATE "C" NOT NULL,
    op TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    linked_task TEXT COLLATE "C" NOT NULL DEFAULT '',
    merged_into TEXT COLLATE "C" NOT NULL DEFAULT '',
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    grant_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    canonical_data_digest TEXT COLLATE "C" NOT NULL,
    authorization_evidence_coordinate TEXT COLLATE "C" NOT NULL DEFAULT '',
    disposition TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    projection_digest TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX intake_decision_subject_idx
    ON intake_decisions(repository, generation_id, intake, created_at, event_id);
CREATE INDEX intake_decision_pin_idx
    ON intake_decisions(repository, generation_id, intake_event_id);
CREATE INDEX intake_decision_task_idx
    ON intake_decisions(repository, generation_id, linked_task);
CREATE INDEX intake_decision_merged_idx
    ON intake_decisions(repository, generation_id, merged_into);

-- The folded projection: one row per intake coordinate.
--
-- `disposition` is stored alongside `baseline_disposition` so a reader can tell
-- a moderator's override from the policy's own answer. Both may be empty, which
-- means admission is unresolved -- not quarantined. "I could not tell" and "this
-- is spam" must never share a value.
--
-- There is deliberately no `breached` column. Whether a deadline has been
-- missed depends on when you ask: a generation folded at 09:59 would record
-- "not breached" and a rebuild of the identical signed corpus at 10:01 would
-- record "breached", so an activation comparison would fail for no reason but
-- the clock. The deadline and the evidence that answered it are stored; breach
-- is derived by the reader, at the instant they read.
--
-- Quarantined rows are stored exactly like admitted ones. Filtering them out
-- here would make quarantine unrecoverable and break the one thing it is for:
-- being listable by a triager. Who may see them is a service read rule, decided
-- above this layer against a caller identity this layer does not have.
CREATE TABLE intake_triage_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    submitter TEXT COLLATE "C" NOT NULL,
    intake_id TEXT COLLATE "C" NOT NULL,
    has_request BIGINT NOT NULL DEFAULT 0,
    current_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    submitted_at BIGINT NOT NULL DEFAULT 0,
    state TEXT COLLATE "C" NOT NULL,
    state_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    baseline_disposition TEXT COLLATE "C" NOT NULL DEFAULT '',
    disposition TEXT COLLATE "C" NOT NULL DEFAULT '',
    disposition_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    applied_policy_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    linked_task TEXT COLLATE "C" NOT NULL DEFAULT '',
    merged_into TEXT COLLATE "C" NOT NULL DEFAULT '',
    snooze_until BIGINT NOT NULL DEFAULT 0,
    route_queue TEXT COLLATE "C" NOT NULL DEFAULT '',
    sla_policy TEXT COLLATE "C" NOT NULL DEFAULT '',
    respond_by BIGINT NOT NULL DEFAULT 0,
    resolve_by BIGINT NOT NULL DEFAULT 0,
    responded_at BIGINT NOT NULL DEFAULT 0,
    resolved_at BIGINT NOT NULL DEFAULT 0,
    sla_settled BIGINT NOT NULL DEFAULT 1,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    projection_digest TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, coordinate),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX intake_triage_disposition_idx
    ON intake_triage_projections(repository, generation_id, disposition, submitted_at, coordinate);
CREATE INDEX intake_triage_submitter_idx
    ON intake_triage_projections(repository, generation_id, submitter, submitted_at, coordinate);
CREATE INDEX intake_triage_state_idx
    ON intake_triage_projections(repository, generation_id, state, submitted_at, coordinate);
CREATE INDEX intake_triage_task_idx
    ON intake_triage_projections(repository, generation_id, linked_task);
