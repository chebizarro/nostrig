-- PostgreSQL mirror of 0014_saved_views.sql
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

-- Saved-view and per-user view-intent projections. All four tables are
-- generation-scoped and disposable: they are re-derived from retained valid
-- events, so this migration performs no raw-data backfill and touches no task,
-- team, grant, workflow, project, or cycle table. An existing index gains view
-- state by rebuilding, not by translation.
--
-- Revisions and projections are separate for the same reason every other typed
-- entity separates them. The projection answers "what is this view now"; the
-- revision table answers "what exactly did the revision this run, this cursor,
-- or this subscription pinned look like", which has to stay answerable after
-- the view has been edited. A pinned membership delta is only checkable because
-- that second question keeps an answer.
--
-- The view projection is keyed by (repository, scope_token, entity_id) rather
-- than by coordinate. Those are exactly the components a kind-30910 `d` value is
-- built from, so two roots signed by different authors for one identity resolve
-- to one row -- which is what a relay would do with them -- instead of two rows
-- only one of which any relay could serve.
--
-- entity_id is the composed `<scope>.<view-id>`. The scope prefix is inside the
-- signed identity, so a personal view and a repository view of one name are two
-- rows here exactly as they are two events on a relay; without it, one row would
-- be claimed by two different authorization rules.

CREATE TABLE saved_view_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    scope_token TEXT COLLATE "C" NOT NULL,
    entity_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    view_id TEXT COLLATE "C" NOT NULL,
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
CREATE INDEX saved_view_revision_identity_idx
    ON saved_view_revisions(repository, generation_id, scope_token, entity_id, created_at, event_id);
CREATE INDEX saved_view_revision_previous_idx
    ON saved_view_revisions(repository, generation_id, scope_token, entity_id, previous_event_id);
CREATE INDEX saved_view_revision_coordinate_idx
    ON saved_view_revisions(repository, generation_id, coordinate);

CREATE TABLE saved_view_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    scope_token TEXT COLLATE "C" NOT NULL,
    entity_id TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    view_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    visibility TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    deleted BIGINT NOT NULL DEFAULT 0,
    name TEXT COLLATE "C" NOT NULL DEFAULT '',
    time_zone TEXT COLLATE "C" NOT NULL DEFAULT '',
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
CREATE UNIQUE INDEX saved_view_projection_coordinate_idx
    ON saved_view_projections(repository, generation_id, coordinate);
-- Listing order is (scope_token, scope, view_id): the anchor is what a relay
-- query names, and the scope groups personal and repository views that share it.
CREATE INDEX saved_view_projection_scope_idx
    ON saved_view_projections(repository, generation_id, scope_token, scope, view_id);
CREATE INDEX saved_view_projection_owner_idx
    ON saved_view_projections(repository, generation_id, owner, scope, view_id);
CREATE INDEX saved_view_projection_team_idx
    ON saved_view_projections(repository, generation_id, team, scope, view_id);
CREATE INDEX saved_view_projection_visibility_idx
    ON saved_view_projections(repository, generation_id, visibility, deleted, view_id);
CREATE INDEX saved_view_projection_event_idx
    ON saved_view_projections(repository, generation_id, event_id);

-- Per-user intent. Unlike every other family the owner is part of the key, and
-- it has to be: every principal's intent about one view carries the same `d`
-- value, so the replaceable identity is genuinely (author, d). Two owners are
-- two events a relay serves side by side, not two claims on one row.
CREATE TABLE view_user_intent_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    intent_id TEXT COLLATE "C" NOT NULL,
    view_coordinate TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    favorite BIGINT NOT NULL DEFAULT 0,
    subscribed BIGINT NOT NULL DEFAULT 0,
    view_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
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
CREATE INDEX view_user_intent_revision_identity_idx
    ON view_user_intent_revisions(repository, generation_id, owner, intent_id, created_at, event_id);
CREATE INDEX view_user_intent_revision_previous_idx
    ON view_user_intent_revisions(repository, generation_id, owner, intent_id, previous_event_id);
CREATE INDEX view_user_intent_revision_view_idx
    ON view_user_intent_revisions(repository, generation_id, view_coordinate);

CREATE TABLE view_user_intent_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    owner TEXT COLLATE "C" NOT NULL,
    intent_id TEXT COLLATE "C" NOT NULL,
    view_coordinate TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL,
    favorite BIGINT NOT NULL DEFAULT 0,
    subscribed BIGINT NOT NULL DEFAULT 0,
    view_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    target_type TEXT COLLATE "C" NOT NULL DEFAULT '',
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    completeness TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL DEFAULT '',
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, owner, intent_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX view_user_intent_projection_view_idx
    ON view_user_intent_projections(repository, generation_id, view_coordinate, owner);
CREATE INDEX view_user_intent_projection_owner_idx
    ON view_user_intent_projections(repository, generation_id, owner, favorite, subscribed);
CREATE INDEX view_user_intent_projection_event_idx
    ON view_user_intent_projections(repository, generation_id, event_id);
