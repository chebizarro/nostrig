-- PostgreSQL mirror of 0023_dashboards.sql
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

-- Dashboard projections. Both tables are generation-scoped and disposable:
-- they are re-derived from retained valid events, so this migration performs
-- no raw-data backfill and touches nothing that exists. An existing index
-- gains dashboard state by rebuilding, not by translation.
--
-- The layout mirrors the saved-view family deliberately. A dashboard follows
-- the same scope/lineage model — per-identity replaceable lineage under a
-- namespaced `d` value keyed by (repository, scope_token, entity_id) — so its
-- rows are keyed and indexed the same way, and a reader of one family reads
-- the other without learning a second rule.
--
-- A dashboard row stores QUESTIONS only: the record_json is the signed widget
-- list, and no table here can hold a rendered answer. Answers derive at
-- render time from retained canonical history.

CREATE TABLE dashboard_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    scope_token TEXT COLLATE "C" NOT NULL,
    entity_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    dashboard_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    visibility TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    deleted BIGINT NOT NULL DEFAULT 0,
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
CREATE INDEX dashboard_revision_identity_idx
    ON dashboard_revisions(repository, generation_id, scope_token, entity_id, created_at, event_id);
CREATE INDEX dashboard_revision_previous_idx
    ON dashboard_revisions(repository, generation_id, scope_token, entity_id, previous_event_id);
CREATE INDEX dashboard_revision_coordinate_idx
    ON dashboard_revisions(repository, generation_id, coordinate);

CREATE TABLE dashboard_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    scope_token TEXT COLLATE "C" NOT NULL,
    entity_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    dashboard_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    visibility TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    deleted BIGINT NOT NULL DEFAULT 0,
    name TEXT COLLATE "C" NOT NULL DEFAULT '',
    widget_count BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, scope_token, entity_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX dashboard_projection_coordinate_idx
    ON dashboard_projections(repository, generation_id, coordinate);
CREATE INDEX dashboard_projection_scope_idx
    ON dashboard_projections(repository, generation_id, scope_token, scope, dashboard_id);
CREATE INDEX dashboard_projection_owner_idx
    ON dashboard_projections(repository, generation_id, owner, scope, dashboard_id);
CREATE INDEX dashboard_projection_team_idx
    ON dashboard_projections(repository, generation_id, team, scope, dashboard_id);
CREATE INDEX dashboard_projection_event_idx
    ON dashboard_projections(repository, generation_id, event_id);
