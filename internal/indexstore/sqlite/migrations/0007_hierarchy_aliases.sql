ALTER TABLE task_projections ADD COLUMN display_alias TEXT NOT NULL DEFAULT '';

CREATE TABLE task_projection_aliases (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    alias TEXT NOT NULL,
    is_display INTEGER NOT NULL CHECK (is_display IN (0, 1)),
    PRIMARY KEY (repository, generation_id, task_id, alias),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_projection_aliases_lookup_idx
    ON task_projection_aliases(repository, generation_id, alias, task_id);
CREATE UNIQUE INDEX task_projection_display_alias_unique_idx
    ON task_projection_aliases(repository, generation_id, alias)
    WHERE is_display=1;

CREATE TABLE display_alias_reservations (
    repository TEXT NOT NULL,
    team_id TEXT NOT NULL DEFAULT '',
    task_id TEXT NOT NULL,
    parent_task_id TEXT NOT NULL DEFAULT '',
    alias TEXT NOT NULL,
    alias_kind TEXT NOT NULL CHECK (alias_kind IN ('final', 'imported', 'provisional')),
    ordinal INTEGER NOT NULL DEFAULT 0 CHECK (ordinal >= 0),
    allocation_id TEXT NOT NULL,
    request_prefix TEXT NOT NULL DEFAULT '',
    preferred_alias TEXT NOT NULL DEFAULT '',
    created_at_ns INTEGER NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, task_id),
    UNIQUE (repository, alias),
    UNIQUE (repository, allocation_id)
);

CREATE TABLE display_alias_counters (
    repository TEXT NOT NULL,
    parent_task_id TEXT NOT NULL,
    next_ordinal INTEGER NOT NULL CHECK (next_ordinal > 0),
    PRIMARY KEY (repository, parent_task_id)
);
