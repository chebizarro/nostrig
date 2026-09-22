-- PostgreSQL mirror of 0019_customer_directory.sql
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

-- Customer-directory projections are generation-scoped and disposable. The
-- signed kind-30910 revisions are the authority; rebuild recreates these rows.
CREATE TABLE customer_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    customer_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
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
CREATE INDEX customer_revision_identity_idx
    ON customer_revisions(repository, generation_id, customer_id, created_at, event_id);
CREATE INDEX customer_revision_previous_idx
    ON customer_revisions(repository, generation_id, customer_id, previous_event_id);

CREATE TABLE customer_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    customer_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    name TEXT COLLATE "C" NOT NULL,
    tier TEXT COLLATE "C" NOT NULL,
    archived BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, customer_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX customer_projection_coordinate_idx
    ON customer_projections(repository, generation_id, coordinate);
CREATE INDEX customer_projection_tier_idx
    ON customer_projections(repository, generation_id, tier, archived, name, coordinate);

-- Reverse links are derived from the winning customer revision. There is no
-- independently writable task/intake copy and no persisted visibility-sensitive count.
CREATE TABLE customer_request_links (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    customer_id TEXT COLLATE "C" NOT NULL,
    customer_coordinate TEXT COLLATE "C" NOT NULL,
    request_kind TEXT COLLATE "C" NOT NULL,
    request_ref TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (repository, generation_id, customer_id, request_kind, request_ref),
    FOREIGN KEY (repository, generation_id, customer_id)
        REFERENCES customer_projections(repository, generation_id, customer_id) ON DELETE CASCADE
);
CREATE INDEX customer_request_reverse_idx
    ON customer_request_links(repository, generation_id, request_kind, request_ref, customer_coordinate);
