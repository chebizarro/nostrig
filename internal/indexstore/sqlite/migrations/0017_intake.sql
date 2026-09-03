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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    settings_digest TEXT NOT NULL,
    settings_json BLOB NOT NULL,
    resolved_at INTEGER NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    submitter TEXT NOT NULL,
    intake_id TEXT NOT NULL,
    source TEXT NOT NULL,
    sla_policy TEXT NOT NULL DEFAULT '',
    configuration_event_id TEXT NOT NULL DEFAULT '',
    supersedes_intake TEXT NOT NULL DEFAULT '',
    has_proof_of_work INTEGER NOT NULL DEFAULT 0,
    declared_difficulty_bits INTEGER NOT NULL DEFAULT 0,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    canonical_data_digest TEXT NOT NULL,
    authorization_evidence_coordinate TEXT NOT NULL DEFAULT '',
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    projection_digest TEXT NOT NULL,
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    default_sla_policy TEXT NOT NULL DEFAULT '',
    policy_count INTEGER NOT NULL DEFAULT 0,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    canonical_data_digest TEXT NOT NULL,
    authorization_evidence_coordinate TEXT NOT NULL DEFAULT '',
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    projection_digest TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX intake_configuration_revision_identity_idx
    ON intake_configuration_revisions(repository, generation_id, created_at, event_id);

CREATE TABLE intake_configuration_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    default_sla_policy TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    projection_digest TEXT NOT NULL,
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    intake TEXT NOT NULL,
    intake_event_id TEXT NOT NULL,
    op TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    linked_task TEXT NOT NULL DEFAULT '',
    merged_into TEXT NOT NULL DEFAULT '',
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    grant_event_id TEXT NOT NULL DEFAULT '',
    canonical_data_digest TEXT NOT NULL,
    authorization_evidence_coordinate TEXT NOT NULL DEFAULT '',
    disposition TEXT NOT NULL,
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    projection_digest TEXT NOT NULL,
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    submitter TEXT NOT NULL,
    intake_id TEXT NOT NULL,
    has_request INTEGER NOT NULL DEFAULT 0,
    current_event_id TEXT NOT NULL DEFAULT '',
    submitted_at INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    state_event_id TEXT NOT NULL DEFAULT '',
    baseline_disposition TEXT NOT NULL DEFAULT '',
    disposition TEXT NOT NULL DEFAULT '',
    disposition_event_id TEXT NOT NULL DEFAULT '',
    applied_policy_event_id TEXT NOT NULL DEFAULT '',
    linked_task TEXT NOT NULL DEFAULT '',
    merged_into TEXT NOT NULL DEFAULT '',
    snooze_until INTEGER NOT NULL DEFAULT 0,
    route_queue TEXT NOT NULL DEFAULT '',
    sla_policy TEXT NOT NULL DEFAULT '',
    respond_by INTEGER NOT NULL DEFAULT 0,
    resolve_by INTEGER NOT NULL DEFAULT 0,
    responded_at INTEGER NOT NULL DEFAULT 0,
    resolved_at INTEGER NOT NULL DEFAULT 0,
    sla_settled INTEGER NOT NULL DEFAULT 1,
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    projection_digest TEXT NOT NULL,
    record_json BLOB NOT NULL,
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
