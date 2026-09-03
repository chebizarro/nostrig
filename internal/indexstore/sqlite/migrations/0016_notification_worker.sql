-- Notification worker operational state: the source feed a run replays, the
-- cursor that says how far it got, and the adapter outbox that carries
-- everything after canonical Nostr publication.
--
-- These are a separate migration from 0015 rather than an edit to it because
-- 0015 has shipped: a migration's checksum is its identity, so changing an
-- applied one turns every existing index into a refusal. They are separate in
-- kind too -- 0015 holds what a reader answers from, these hold what a worker is
-- in the middle of doing -- and only one of the two is worth keeping if a
-- deployment never runs a worker.
--
-- Everything here is generation-scoped and disposable. A reset discards the
-- cursor along with the projections, so the next run rebuilds from the earliest
-- source it can see and re-derives notifications it has already delivered. That
-- is safe, and it is the whole reason the idempotency key exists: a repeat
-- coalesces into the item that is already there.

-- One row per authoritative event a notification rule may be derived from.
--
-- input_sequence is arrival order and (created_at, event_id) is semantic order.
-- Both are kept because they answer different questions: a run scans forward by
-- arrival to find work it has not seen, and evaluates in semantic order so the
-- answer does not depend on what a relay happened to send first. An event that
-- arrives late lowers the dirty watermark rather than being appended to the end.
CREATE TABLE notification_sources (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    source_type TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    input_sequence INTEGER NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    team TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_source_semantic_idx
    ON notification_sources(repository, generation_id, created_at, event_id);
CREATE INDEX notification_source_arrival_idx
    ON notification_sources(repository, generation_id, input_sequence);
CREATE INDEX notification_source_task_idx
    ON notification_sources(repository, generation_id, task_id, created_at, event_id);

-- One row per worker identity per generation.
--
-- The cursor is two watermarks, not one. inspected_sequence is how far arrival
-- order has been scanned; evaluated_at/evaluated_event is how far semantic
-- order has been derived. dirty_from is the earliest semantic tuple a late
-- arrival has invalidated, and it is what makes late evidence deterministic
-- instead of lost.
CREATE TABLE notification_worker_cursors (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    worker_identity TEXT NOT NULL,
    inspected_sequence INTEGER NOT NULL DEFAULT 0,
    evaluated_created_at INTEGER NOT NULL DEFAULT 0,
    evaluated_event_id TEXT NOT NULL DEFAULT '',
    dirty_created_at INTEGER NOT NULL DEFAULT 0,
    dirty_event_id TEXT NOT NULL DEFAULT '',
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (repository, generation_id, worker_identity),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);

-- One row per source event whose derivation could not be settled.
--
-- Incomplete evidence produces no candidates at all, so the work has to be
-- remembered somewhere or it is simply dropped. A pending row is retried when
-- anything it depended on changes; the reason is stable so an operator can see
-- which kind of evidence is missing rather than that "something" was.
CREATE TABLE notification_pending_derivations (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    worker_identity TEXT NOT NULL,
    source_event_id TEXT NOT NULL,
    source_created_at INTEGER NOT NULL,
    reasons TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 1,
    first_seen_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (repository, generation_id, worker_identity, source_event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_pending_semantic_idx
    ON notification_pending_derivations(repository, generation_id, worker_identity, source_created_at, source_event_id);

-- One row per adapter delivery attempt stream.
--
-- An adapter job is created only after the canonical Nostr delivery is
-- complete, and it can never affect that delivery: a dead-lettered webhook is a
-- webhook problem, not a notification that failed to happen. Retry is bounded
-- here precisely because Nostr publication's is not.
CREATE TABLE notification_adapter_outbox (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    recipient TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    channel TEXT NOT NULL,
    target_ref TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, recipient, idempotency_key, channel, target_ref),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX notification_adapter_due_idx
    ON notification_adapter_outbox(repository, generation_id, state, next_attempt_at);
