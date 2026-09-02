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
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    scope TEXT NOT NULL,
    team TEXT NOT NULL DEFAULT '',
    coordinate TEXT NOT NULL,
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
CREATE INDEX workflow_revision_scope_idx
    ON workflow_configuration_revisions(repository, generation_id, scope, created_at, event_id);
CREATE INDEX workflow_revision_previous_idx
    ON workflow_configuration_revisions(repository, generation_id, scope, previous_event_id);

CREATE TABLE workflow_configuration_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    scope TEXT NOT NULL,
    team TEXT NOT NULL DEFAULT '',
    coordinate TEXT NOT NULL,
    event_id TEXT NOT NULL,
    previous_event_id TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    initial_state_id TEXT NOT NULL,
    completeness TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, scope),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX workflow_projection_team_idx
    ON workflow_configuration_projections(repository, generation_id, team, scope);
CREATE INDEX workflow_projection_event_idx
    ON workflow_configuration_projections(repository, generation_id, event_id);
