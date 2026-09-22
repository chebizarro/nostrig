-- PostgreSQL mirror of 0011_workflow_configuration.sql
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

-- Workflow-configuration projections. Both tables are generation-scoped and
-- disposable: they are re-derived from retained valid events, so this migration
-- performs no raw-data backfill and touches no task, team, or grant table.
--
-- Two tables exist because a configuration has two distinct readers. The
-- projection answers "what governs this scope now"; the revision table answers
-- "what exactly did this pinned operation run under", which stays answerable
-- after the configuration has moved on. Keying the projection by scope rather
-- than by entity coordinate is what makes a scope have exactly one effective
-- configuration: two authorized authors are competing revisions of one row.

CREATE TABLE workflow_configuration_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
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
CREATE INDEX workflow_revision_scope_idx
    ON workflow_configuration_revisions(repository, generation_id, scope, created_at, event_id);
CREATE INDEX workflow_revision_previous_idx
    ON workflow_configuration_revisions(repository, generation_id, scope, previous_event_id);

CREATE TABLE workflow_configuration_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    coordinate TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    initial_state_id TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, scope),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX workflow_projection_team_idx
    ON workflow_configuration_projections(repository, generation_id, team, scope);
CREATE INDEX workflow_projection_event_idx
    ON workflow_configuration_projections(repository, generation_id, event_id);
