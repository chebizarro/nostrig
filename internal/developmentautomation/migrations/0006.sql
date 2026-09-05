CREATE TABLE observation_planner_checkpoints (
    logical_key TEXT NOT NULL,
    planner_id TEXT NOT NULL,
    rule_revision TEXT NOT NULL,
    input_digest TEXT NOT NULL,
    planned_at TEXT NOT NULL,
    PRIMARY KEY (logical_key, planner_id),
    FOREIGN KEY (logical_key) REFERENCES logical_observations(logical_key) ON DELETE RESTRICT
) STRICT;
