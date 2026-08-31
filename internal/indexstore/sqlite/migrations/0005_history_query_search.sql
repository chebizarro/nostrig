ALTER TABLE task_projections ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN status TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN status_category TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN assignee TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN priority INTEGER;
ALTER TABLE task_projections ADD COLUMN issue_type TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN queue TEXT NOT NULL DEFAULT '';
ALTER TABLE task_projections ADD COLUMN created_at INTEGER;
ALTER TABLE task_projections ADD COLUMN updated_at INTEGER;
ALTER TABLE task_projections ADD COLUMN due_at INTEGER;
ALTER TABLE task_projections ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1));
ALTER TABLE task_projections ADD COLUMN query_digest TEXT NOT NULL DEFAULT '';

CREATE INDEX task_projections_status_query_idx
    ON task_projections(repository, generation_id, status, task_id);
CREATE INDEX task_projections_status_category_query_idx
    ON task_projections(repository, generation_id, status_category, task_id);
CREATE INDEX task_projections_assignee_query_idx
    ON task_projections(repository, generation_id, assignee, task_id);
CREATE INDEX task_projections_priority_query_idx
    ON task_projections(repository, generation_id, priority, task_id);
CREATE INDEX task_projections_issue_type_query_idx
    ON task_projections(repository, generation_id, issue_type, task_id);
CREATE INDEX task_projections_parent_query_idx
    ON task_projections(repository, generation_id, parent_id, task_id);
CREATE INDEX task_projections_queue_query_idx
    ON task_projections(repository, generation_id, queue, task_id);
CREATE INDEX task_projections_created_query_idx
    ON task_projections(repository, generation_id, created_at, task_id);
CREATE INDEX task_projections_updated_query_idx
    ON task_projections(repository, generation_id, updated_at, task_id);
CREATE INDEX task_projections_due_query_idx
    ON task_projections(repository, generation_id, due_at, task_id);

CREATE TABLE task_projection_labels (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    label TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id, label),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_projection_labels_lookup_idx
    ON task_projection_labels(repository, generation_id, label, task_id);

CREATE TABLE task_search_documents (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    document_json BLOB NOT NULL,
    hashed_tokens TEXT NOT NULL,
    query_digest TEXT NOT NULL,
    PRIMARY KEY (repository, generation_id, task_id),
    FOREIGN KEY (repository, generation_id, task_id)
        REFERENCES task_projections(repository, generation_id, task_id) ON DELETE CASCADE
);
CREATE INDEX task_search_documents_digest_idx
    ON task_search_documents(repository, generation_id, query_digest, task_id);

CREATE TABLE index_features (
    name TEXT PRIMARY KEY,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    detail TEXT NOT NULL DEFAULT ''
);
