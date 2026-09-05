CREATE TABLE forge_write_actions (
    write_key TEXT PRIMARY KEY,
    manifest_action_key TEXT NOT NULL REFERENCES automation_actions(action_key) ON DELETE RESTRICT,
    materialized_event_id TEXT NOT NULL,
    repository_binding TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (provider IN ('gitea','github','gitlab')),
    write_kind TEXT NOT NULL CHECK (write_kind IN ('comment','status')),
    write_json BLOB NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('pending','retryable','applied')),
    receipt_json BLOB,
    safe_error_code TEXT,
    safe_error_message TEXT,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX forge_write_actions_pending ON forge_write_actions(state, created_at, write_key);
