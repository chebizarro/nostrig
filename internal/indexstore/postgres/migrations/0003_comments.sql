-- PostgreSQL mirror of 0003_comments.sql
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

ALTER TABLE task_projections ADD COLUMN comments_digest TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN comment_revisions_digest TEXT COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE task_comments (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    comment_id TEXT COLLATE "C" NOT NULL,
    mode TEXT COLLATE "C" NOT NULL CHECK (mode IN ('comment', 'note')),
    parent_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    creator TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    current_revision_id TEXT COLLATE "C" NOT NULL,
    deleted BIGINT NOT NULL CHECK (deleted IN (0, 1)),
    sort_ordinal BIGINT NOT NULL CHECK (sort_ordinal >= 0),
    canonical_json BYTEA NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, comment_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_comments_mode_order_idx
    ON task_comments(repository, generation_id, task_id, mode, sort_ordinal, comment_id);
CREATE INDEX task_comments_thread_idx
    ON task_comments(repository, generation_id, task_id, parent_id, sort_ordinal);

CREATE TABLE task_comment_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    comment_id TEXT COLLATE "C" NOT NULL,
    revision_event_id TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL CHECK (action IN ('create', 'edit', 'delete')),
    actor TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    revision_ordinal BIGINT NOT NULL CHECK (revision_ordinal >= 0),
    moderated BIGINT NOT NULL CHECK (moderated IN (0, 1)),
    canonical_json BYTEA NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, comment_id, revision_event_id),
    FOREIGN KEY (repository, generation_id, task_id, comment_id)
        REFERENCES task_comments(repository, generation_id, task_id, comment_id) ON DELETE CASCADE
);
CREATE INDEX task_comment_revisions_audit_idx
    ON task_comment_revisions(repository, generation_id, task_id, comment_id, revision_ordinal, revision_event_id);
