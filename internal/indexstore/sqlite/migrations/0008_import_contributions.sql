CREATE TABLE import_contributions (
    event_id TEXT PRIMARY KEY REFERENCES valid_events(event_id) ON DELETE CASCADE,
    repository TEXT NOT NULL,
    batch_id TEXT NOT NULL,
    source TEXT NOT NULL,
    source_id TEXT NOT NULL,
    domain TEXT NOT NULL,
    operation_selector TEXT NOT NULL,
    task_id TEXT NOT NULL DEFAULT '',
    memory_id TEXT NOT NULL DEFAULT '',
    actor TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    input_sequence INTEGER NOT NULL,
    record_json BLOB NOT NULL
);

CREATE INDEX import_contributions_repository_batch_event
    ON import_contributions(repository, batch_id, event_id);
CREATE INDEX import_contributions_repository_source_source_id
    ON import_contributions(repository, source, source_id);
CREATE INDEX import_contributions_batch_time_event
    ON import_contributions(batch_id, created_at, event_id);
