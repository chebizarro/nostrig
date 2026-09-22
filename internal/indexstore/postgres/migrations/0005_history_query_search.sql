-- PostgreSQL mirror of 0005_history_query_search.sql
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

ALTER TABLE task_projections ADD COLUMN title TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN status TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN status_category TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN assignee TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN priority BIGINT;
ALTER TABLE task_projections ADD COLUMN issue_type TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN parent_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN queue TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN created_at BIGINT;
ALTER TABLE task_projections ADD COLUMN updated_at BIGINT;
ALTER TABLE task_projections ADD COLUMN due_at BIGINT;
ALTER TABLE task_projections ADD COLUMN deleted BIGINT NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1));
ALTER TABLE task_projections ADD COLUMN query_digest TEXT COLLATE "C" NOT NULL DEFAULT '';

CREATE INDEX task_projections_status_query_idx
    ON task_projections(repository, generation_id, status, task_id);
CREATE INDEX task_projections_status_category_query_idx
    ON task_projections(repository, generation_id, status_category, task_id);
CREATE INDEX task_projections_assignee_query_idx
    ON task_projections(repository, generation_id, assignee, task_id);
CREATE INDEX task_projections_priority_query_idx
    ON task_projections(repository, generation_id, priority, task_id);
CREATE INDEX task_projections_issue_type_query_idx
    ON task_projections(repository, generation_id, issue_type, task_id);
CREATE INDEX task_projections_parent_query_idx
    ON task_projections(repository, generation_id, parent_id, task_id);
CREATE INDEX task_projections_queue_query_idx
    ON task_projections(repository, generation_id, queue, task_id);
CREATE INDEX task_projections_created_query_idx
    ON task_projections(repository, generation_id, created_at, task_id);
CREATE INDEX task_projections_updated_query_idx
    ON task_projections(repository, generation_id, updated_at, task_id);
CREATE INDEX task_projections_due_query_idx
    ON task_projections(repository, generation_id, due_at, task_id);

CREATE TABLE task_projection_labels (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    label TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, label),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_projection_labels_lookup_idx
    ON task_projection_labels(repository, generation_id, label, task_id);

CREATE TABLE task_search_documents (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    document_json BYTEA NOT NULL,
    hashed_tokens TEXT COLLATE "C" NOT NULL,
    query_digest TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_search_documents_digest_idx
    ON task_search_documents(repository, generation_id, query_digest, task_id);

CREATE TABLE index_features (
    name TEXT COLLATE "C" PRIMARY KEY,
    enabled BIGINT NOT NULL CHECK (enabled IN (0, 1)),
    detail TEXT COLLATE "C" NOT NULL DEFAULT ''
);
