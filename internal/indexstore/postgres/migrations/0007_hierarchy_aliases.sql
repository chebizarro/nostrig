-- PostgreSQL mirror of 0007_hierarchy_aliases.sql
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

ALTER TABLE task_projections ADD COLUMN display_alias TEXT COLLATE "C" NOT NULL DEFAULT '';

CREATE TABLE task_projection_aliases (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    task_id TEXT COLLATE "C" NOT NULL,
    alias TEXT COLLATE "C" NOT NULL,
    is_display BIGINT NOT NULL CHECK (is_display IN (0, 1)),
    PRIMARY KEY (repository, generation_id, task_id, alias),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_projection_aliases_lookup_idx
    ON task_projection_aliases(repository, generation_id, alias, task_id);
CREATE UNIQUE INDEX task_projection_display_alias_unique_idx
    ON task_projection_aliases(repository, generation_id, alias)
    WHERE is_display=1;

CREATE TABLE display_alias_reservations (
    repository TEXT COLLATE "C" NOT NULL,
    team_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    task_id TEXT COLLATE "C" NOT NULL,
    parent_task_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    alias TEXT COLLATE "C" NOT NULL,
    alias_kind TEXT COLLATE "C" NOT NULL CHECK (alias_kind IN ('final', 'imported', 'provisional')),
    ordinal BIGINT NOT NULL DEFAULT 0 CHECK (ordinal >= 0),
    allocation_id TEXT COLLATE "C" NOT NULL,
    request_prefix TEXT COLLATE "C" NOT NULL DEFAULT '',
    preferred_alias TEXT COLLATE "C" NOT NULL DEFAULT '',
    created_at_ns BIGINT NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, task_id),
    UNIQUE (repository, alias),
    UNIQUE (repository, allocation_id)
);

CREATE TABLE display_alias_counters (
    repository TEXT COLLATE "C" NOT NULL,
    parent_task_id TEXT COLLATE "C" NOT NULL,
    next_ordinal BIGINT NOT NULL CHECK (next_ordinal > 0),
    PRIMARY KEY (repository, parent_task_id)
);
