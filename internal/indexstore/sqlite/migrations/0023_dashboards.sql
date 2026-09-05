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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    scope_token TEXT NOT NULL,
    entity_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    scope TEXT NOT NULL,
    dashboard_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    team TEXT NOT NULL DEFAULT '',
    visibility TEXT NOT NULL,
    action TEXT NOT NULL,
    deleted INTEGER NOT NULL DEFAULT 0,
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
CREATE INDEX dashboard_revision_identity_idx
    ON dashboard_revisions(repository, generation_id, scope_token, entity_id, created_at, event_id);
CREATE INDEX dashboard_revision_previous_idx
    ON dashboard_revisions(repository, generation_id, scope_token, entity_id, previous_event_id);
CREATE INDEX dashboard_revision_coordinate_idx
    ON dashboard_revisions(repository, generation_id, coordinate);

CREATE TABLE dashboard_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    scope_token TEXT NOT NULL,
    entity_id TEXT NOT NULL,
    coordinate TEXT NOT NULL,
    scope TEXT NOT NULL,
    dashboard_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    team TEXT NOT NULL DEFAULT '',
    visibility TEXT NOT NULL,
    action TEXT NOT NULL,
    deleted INTEGER NOT NULL DEFAULT 0,
    name TEXT NOT NULL DEFAULT '',
    widget_count INTEGER NOT NULL DEFAULT 0,
    event_id TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    completeness TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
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
