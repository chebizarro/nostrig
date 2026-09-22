-- PostgreSQL mirror of 0013_cycle_entities.sql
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

-- Cycle projections. Both tables are generation-scoped and disposable: they are
-- re-derived from retained valid events, so this migration performs no raw-data
-- backfill and touches no task, team, grant, workflow, or project table. An
-- existing index gains cycle state by rebuilding, not by translation.
--
-- Revisions and projections are separate for the same reason every other typed
-- entity separates them. The projection answers "what is this cycle now"; the
-- revision table answers "what exactly did the cycle this successor pinned look
-- like", which stays answerable after that cycle has been revised. A sequence
-- chain is verifiable only because that second question keeps an answer.
--
-- The projection is keyed by (repository, scope, cycle_id) rather than by
-- coordinate. Those are exactly the components a kind-30910 `d` value is built
-- from, so two roots signed by different authors for one identity resolve to one
-- row -- which is what a relay would do with them -- instead of two rows only
-- one of which any relay could serve.
--
-- scope is the entity's own address: a team coordinate for a team cycle and the
-- repository coordinate for a teamless one. It is indexed because the sequence
-- chain is a per-scope structure: admitting cycle N+1 requires reading cycle N,
-- which is a different coordinate in the same scope.

CREATE TABLE cycle_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    cycle_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    sequence BIGINT NOT NULL,
    predecessor_cycle TEXT COLLATE "C" NOT NULL DEFAULT '',
    predecessor_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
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
CREATE INDEX cycle_revision_identity_idx
    ON cycle_revisions(repository, generation_id, scope, cycle_id, created_at, event_id);
CREATE INDEX cycle_revision_scope_sequence_idx
    ON cycle_revisions(repository, generation_id, scope, sequence, created_at, event_id);
CREATE INDEX cycle_revision_previous_idx
    ON cycle_revisions(repository, generation_id, scope, cycle_id, previous_event_id);
CREATE INDEX cycle_revision_predecessor_idx
    ON cycle_revisions(repository, generation_id, predecessor_cycle, predecessor_event_id);
CREATE INDEX cycle_revision_coordinate_idx
    ON cycle_revisions(repository, generation_id, coordinate);

CREATE TABLE cycle_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    cycle_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    action TEXT COLLATE "C" NOT NULL,
    sequence BIGINT NOT NULL,
    predecessor_cycle TEXT COLLATE "C" NOT NULL DEFAULT '',
    predecessor_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    time_zone TEXT COLLATE "C" NOT NULL,
    start_date TEXT COLLATE "C" NOT NULL,
    end_date TEXT COLLATE "C" NOT NULL,
    cooldown_days BIGINT NOT NULL,
    closed BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    chain_reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, scope, cycle_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX cycle_projection_coordinate_idx
    ON cycle_projections(repository, generation_id, coordinate);
-- Scope order is (sequence, coordinate): the sequence is what a reader thinks
-- in, and the coordinate breaks the tie two siblings claiming one number
-- produce, so a conflicted scope still lists in one stable order everywhere.
CREATE INDEX cycle_projection_scope_idx
    ON cycle_projections(repository, generation_id, scope, sequence, coordinate);
CREATE INDEX cycle_projection_team_idx
    ON cycle_projections(repository, generation_id, team, sequence, coordinate);
CREATE INDEX cycle_projection_dates_idx
    ON cycle_projections(repository, generation_id, scope, start_date, end_date);
CREATE INDEX cycle_projection_closed_idx
    ON cycle_projections(repository, generation_id, scope, closed, sequence);
CREATE INDEX cycle_projection_predecessor_idx
    ON cycle_projections(repository, generation_id, predecessor_cycle);
CREATE INDEX cycle_projection_event_idx
    ON cycle_projections(repository, generation_id, event_id);
