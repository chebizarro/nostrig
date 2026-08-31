ALTER TABLE task_projections ADD COLUMN duplicate_of TEXT NOT NULL DEFAULT '';

CREATE INDEX task_projections_duplicate_of_query_idx
    ON task_projections(repository, generation_id, duplicate_of, task_id);
