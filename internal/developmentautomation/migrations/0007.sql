CREATE TABLE materialized_planner_checkpoints (
    action_key TEXT NOT NULL REFERENCES automation_actions(action_key) ON DELETE RESTRICT,
    planner_id TEXT NOT NULL,
    rule_revision TEXT NOT NULL,
    input_digest TEXT NOT NULL,
    materialized_event_id TEXT NOT NULL,
    planned_at TEXT NOT NULL,
    PRIMARY KEY (action_key, planner_id)
);
