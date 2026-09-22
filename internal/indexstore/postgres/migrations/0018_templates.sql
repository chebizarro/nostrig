-- PostgreSQL mirror of 0018_templates.sql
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

-- Template projections. Both tables are generation-scoped and disposable: they
-- are re-derived from retained valid events, so this migration performs no raw
-- data backfill and touches no task, team, grant, workflow, or intake table.
--
-- Two tables exist because a template has two distinct readers, exactly as a
-- workflow configuration does. The projection answers "what does this template
-- say now"; the revision table answers "what exactly did this pinned reference
-- resolve to", and that stays answerable after the template has moved on. It is
-- the second question that makes the whole family safe: a task's exact
-- provenance and an intake request's form pin both name an event ID, and if the
-- revision behind it ever stopped resolving, the only remaining answer would be
-- "whatever the template says today" -- which is precisely the retroactive
-- reinterpretation the pin exists to prevent.
--
-- The projection is keyed by (scope, template_id) rather than by entity
-- coordinate. A scope has many templates, so the id has to be in the key; the
-- author is not, so two authorized admins editing `weekly-report` are competing
-- revisions of one row with a deterministic winner rather than two templates
-- with no precedence between them.

CREATE TABLE template_revisions (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    template_id TEXT COLLATE "C" NOT NULL,
    variant TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    policy TEXT COLLATE "C" NOT NULL,
    policy_event_id TEXT COLLATE "C" NOT NULL,
    recurring BIGINT NOT NULL DEFAULT 0,
    completeness TEXT COLLATE "C" NOT NULL,
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, event_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
-- Ordering by (created_at, event_id) is the same total order replaceable
-- resolution uses, so a fold over these rows is arrival-order independent.
CREATE INDEX template_revision_identity_idx
    ON template_revisions(repository, generation_id, scope, template_id, created_at, event_id);
CREATE INDEX template_revision_previous_idx
    ON template_revisions(repository, generation_id, scope, template_id, previous_event_id);
CREATE INDEX template_revision_variant_idx
    ON template_revisions(repository, generation_id, variant);

CREATE TABLE template_projections (
    repository TEXT COLLATE "C" NOT NULL,
    generation_id TEXT COLLATE "C" NOT NULL,
    scope TEXT COLLATE "C" NOT NULL,
    template_id TEXT COLLATE "C" NOT NULL,
    team TEXT COLLATE "C" NOT NULL DEFAULT '',
    variant TEXT COLLATE "C" NOT NULL,
    coordinate TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    previous_event_id TEXT COLLATE "C" NOT NULL DEFAULT '',
    author TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    -- recurring is an indexed column rather than something a reader derives by
    -- decoding every row, so the recurrence runner asks a question the index can
    -- answer instead of scanning the repository on every tick.
    recurring BIGINT NOT NULL DEFAULT 0,
    completeness TEXT COLLATE "C" NOT NULL,
    row_revision BIGINT NOT NULL CHECK (row_revision > 0),
    record_json BYTEA NOT NULL,
    PRIMARY KEY (repository, generation_id, scope, template_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX template_projection_team_idx
    ON template_projections(repository, generation_id, team, scope, template_id);
CREATE INDEX template_projection_event_idx
    ON template_projections(repository, generation_id, event_id);
CREATE INDEX template_projection_recurring_idx
    ON template_projections(repository, generation_id, recurring, scope, template_id);

-- Intake requests that pin a form definition are indexed by the exact revision
-- they pinned, so a template arriving later can release exactly the requests
-- waiting on it instead of forcing a repository-wide rescan. The column is
-- derived from the request's own signed bytes and is added here rather than in
-- migration 0017 because nothing before this one could resolve it; existing
-- rows carry the empty default until they are re-projected, which is safe
-- because a projection is disposable and re-derived from retained events.
ALTER TABLE intake_request_revisions
    ADD COLUMN form_template_event_id TEXT COLLATE "C" NOT NULL DEFAULT '';
CREATE INDEX intake_request_revision_form_template_idx
    ON intake_request_revisions(repository, generation_id, form_template_event_id);
