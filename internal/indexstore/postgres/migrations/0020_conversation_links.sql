-- PostgreSQL mirror of 0020_conversation_links.sql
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

-- Conversation origin policy and request-link projections are disposable;
-- retained signed events remain authoritative and rebuild recreates these rows.
CREATE TABLE conversation_origin_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository,generation_id,event_id),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);
CREATE INDEX conversation_origin_revision_order_idx ON conversation_origin_revisions(repository,generation_id,created_at,event_id);

CREATE TABLE conversation_origin_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository,generation_id),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);

CREATE TABLE conversation_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    target_kind TEXT COLLATE "C" NOT NULL CHECK (target_kind IN ('task','intake')),
    target TEXT COLLATE "C" NOT NULL,
    frontier_digest TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository,generation_id,target_kind,target),
    FOREIGN KEY (repository,generation_id) REFERENCES repository_generations(repository,generation_id) ON DELETE CASCADE
);
CREATE INDEX conversation_projection_target_idx ON conversation_projections(repository,generation_id,target_kind,target);
