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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    project_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    variant TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    policy TEXT NOT NULL,
    policy_event_id TEXT NOT NULL,
    completeness TEXT NOT NULL,
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    project_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    variant TEXT NOT NULL,
    team TEXT NOT NULL DEFAULT '',
    parent TEXT NOT NULL DEFAULT '',
    owner TEXT NOT NULL,
    lead TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    priority INTEGER NOT NULL,
    roadmap_rank INTEGER NOT NULL,
    archived INTEGER NOT NULL DEFAULT 0,
    event_id TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    project TEXT NOT NULL,
    project_event_id TEXT NOT NULL,
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    health TEXT NOT NULL,
    disposition TEXT NOT NULL,
    completeness TEXT NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX project_health_update_project_idx
    ON project_health_updates(repository, generation_id, project, created_at, event_id);

CREATE TABLE project_health_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    project TEXT NOT NULL,
    seed TEXT NOT NULL,
    health TEXT NOT NULL,
    current_event_id TEXT NOT NULL DEFAULT '',
    frontier_digest TEXT NOT NULL,
    update_count INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, project),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
