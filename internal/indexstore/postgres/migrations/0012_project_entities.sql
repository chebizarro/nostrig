-- PostgreSQL mirror of 0012_project_entities.sql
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

-- Project-family and project-health projections. All four tables are
-- generation-scoped and disposable: they are re-derived from retained valid
-- events, so this migration performs no raw-data backfill and touches no task,
-- team, grant, or workflow table. An existing index gains project state by
-- rebuilding, not by translation.
--
-- Revisions and projections are separate for each family for the same reason
-- workflow configuration separates them. The projection answers "what is this
-- project now"; the revision table answers "what exactly did this health update
-- describe", which stays answerable after the project has moved on.
--
-- The project projection is keyed by (repository, entity_type, id) rather than
-- by coordinate. Those are exactly the components a kind-30910 `d` value is
-- built from, so two roots signed by different authors for the same identity
-- resolve to one row -- which is what a relay would do with them -- instead of
-- two rows only one of which any relay could serve.

CREATE TABLE project_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    entity_type TEXT COLLATE "C" NOT NULL,
    project_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    variant TEXT COLLATE "C" NOT NULL,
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
CREATE INDEX project_revision_identity_idx
    ON project_revisions(repository, generation_id, entity_type, project_id, created_at, event_id);
CREATE INDEX project_revision_previous_idx
    ON project_revisions(repository, generation_id, entity_type, project_id, previous_event_id);
CREATE INDEX project_revision_coordinate_idx
    ON project_revisions(repository, generation_id, coordinate);

CREATE TABLE project_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    entity_type TEXT COLLATE "C" NOT NULL,
    project_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    variant TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    parent TEXT COLLATE "C" NOT NULL DEFAULT '',
    owner TEXT COLLATE "C" NOT NULL,
    lead TEXT COLLATE "C" NOT NULL DEFAULT '',
    status TEXT COLLATE "C" NOT NULL,
    priority BIGINT NOT NULL,
    roadmap_rank BIGINT NOT NULL,
    archived BIGINT NOT NULL DEFAULT 0,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, entity_type, project_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX project_projection_coordinate_idx
    ON project_projections(repository, generation_id, coordinate);
CREATE INDEX project_projection_team_idx
    ON project_projections(repository, generation_id, team, roadmap_rank, coordinate);
CREATE INDEX project_projection_parent_idx
    ON project_projections(repository, generation_id, parent, coordinate);
CREATE INDEX project_projection_variant_idx
    ON project_projections(repository, generation_id, variant, archived, roadmap_rank, coordinate);
CREATE INDEX project_projection_event_idx
    ON project_projections(repository, generation_id, event_id);

CREATE TABLE project_health_updates (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    project TEXT COLLATE "C" NOT NULL,
    project_event_id TEXT COLLATE "C" NOT NULL,
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    health TEXT COLLATE "C" NOT NULL,
    disposition TEXT COLLATE "C" NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX project_health_update_project_idx
    ON project_health_updates(repository, generation_id, project, created_at, event_id);

CREATE TABLE project_health_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    project TEXT COLLATE "C" NOT NULL,
    seed TEXT COLLATE "C" NOT NULL,
    health TEXT COLLATE "C" NOT NULL,
    current_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    frontier_digest TEXT COLLATE "C" NOT NULL,
    update_count BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, project),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
