-- PostgreSQL mirror of 0008_import_contributions.sql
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

CREATE TABLE import_contributions (
    event_id TEXT COLLATE "C" PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE CASCADE,
    repository TEXT COLLATE "C" NOT NULL,
    batch_id TEXT COLLATE "C" NOT NULL,
    source TEXT COLLATE "C" NOT NULL,
    source_id TEXT COLLATE "C" NOT NULL,
    domain TEXT COLLATE "C" NOT NULL,
    operation_selector TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    memory_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    actor TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    input_sequence BIGINT NOT NULL,
    record_json BYTEA NOT NULL
);

CREATE INDEX import_contributions_repository_batch_event
    ON import_contributions(repository, batch_id, event_id);
CREATE INDEX import_contributions_repository_source_source_id
    ON import_contributions(repository, source, source_id);
CREATE INDEX import_contributions_batch_time_event
    ON import_contributions(batch_id, created_at, event_id);
