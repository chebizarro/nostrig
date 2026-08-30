ALTER TABLE task_projections ADD COLUMN comments_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN comment_revisions_digest TEXT NOT NULL DEFAULT '';

CREATE TABLE task_comments (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    comment_id TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('comment', 'note')),
    parent_id TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    current_revision_id TEXT NOT NULL,
    deleted INTEGER NOT NULL CHECK (deleted IN (0, 1)),
    sort_ordinal INTEGER NOT NULL CHECK (sort_ordinal >= 0),
    canonical_json BLOB NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, comment_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_comments_mode_order_idx
    ON task_comments(repository, generation_id, task_id, mode, sort_ordinal, comment_id);
CREATE INDEX task_comments_thread_idx
    ON task_comments(repository, generation_id, task_id, parent_id, sort_ordinal);

CREATE TABLE task_comment_revisions (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    comment_id TEXT NOT NULL,
    revision_event_id TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('create', 'edit', 'delete')),
    actor TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    revision_ordinal INTEGER NOT NULL CHECK (revision_ordinal >= 0),
    moderated INTEGER NOT NULL CHECK (moderated IN (0, 1)),
    canonical_json BLOB NOT NULL,
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, comment_id, revision_event_id),
    FOREIGN KEY (repository, generation_id, task_id, comment_id)
        REFERENCES task_comments(repository, generation_id, task_id, comment_id) ON DELETE CASCADE
);
CREATE INDEX task_comment_revisions_audit_idx
    ON task_comment_revisions(repository, generation_id, task_id, comment_id, revision_ordinal, revision_event_id);
