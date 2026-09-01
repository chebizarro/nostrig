CREATE TABLE formula_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    formula_id TEXT NOT NULL,
    category TEXT NOT NULL,
    event_id TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, formula_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX formula_projection_lookup_idx
    ON formula_projections(repository, generation_id, category, formula_id);

CREATE TABLE molecule_run_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    instance_key TEXT NOT NULL,
    formula_id TEXT NOT NULL,
    category TEXT NOT NULL,
    mode TEXT NOT NULL,
    lifecycle TEXT NOT NULL,
    expires_at INTEGER,
    lifecycle_revision INTEGER NOT NULL CHECK (lifecycle_revision > 0),
    event_id TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, run_id),
    UNIQUE (generation_id, repository, instance_key),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX molecule_run_lookup_idx
    ON molecule_run_projections(repository, generation_id, formula_id, category, run_id);
CREATE INDEX molecule_run_expiry_idx
    ON molecule_run_projections(repository, generation_id, mode, lifecycle, expires_at, run_id);

CREATE TABLE gate_state_projections (
    repository TEXT NOT NULL,
    generation_id TEXT NOT NULL,
    source_task_id TEXT NOT NULL,
    gate_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    decision TEXT NOT NULL DEFAULT '',
    winner_event_id TEXT NOT NULL DEFAULT '',
    proof_revision TEXT NOT NULL,
    row_revision INTEGER NOT NULL CHECK (row_revision > 0),
    record_json BLOB NOT NULL,
    PRIMARY KEY (repository, generation_id, source_task_id, gate_id),
    FOREIGN KEY (repository, generation_id)
        REFERENCES repository_generations(repository, generation_id) ON DELETE CASCADE
);
CREATE INDEX gate_state_lookup_idx
    ON gate_state_projections(repository, generation_id, run_id, gate_id, source_task_id);
