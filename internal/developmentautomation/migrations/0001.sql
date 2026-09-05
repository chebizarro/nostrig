CREATE TABLE source_cursors (
    source_binding TEXT PRIMARY KEY NOT NULL,
    cursor TEXT NOT NULL,
    updated_at TEXT NOT NULL
) STRICT;

CREATE TABLE origin_links (
    source_binding TEXT NOT NULL,
    external_id TEXT NOT NULL,
    revision TEXT NOT NULL,
    action_key TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (source_binding, external_id, revision),
    FOREIGN KEY (action_key) REFERENCES automation_actions(action_key) ON DELETE RESTRICT
) STRICT;

CREATE TABLE automation_actions (
    action_key TEXT PRIMARY KEY NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('observed','signed','published','materialized','conflicted','rejected','suppressed','blocked')),
    action_json BLOB NOT NULL,
    inner_event_json BLOB,
    gift_wrap_event_json BLOB,
    request_event_id TEXT,
    published_event_id TEXT,
    ack_event_id TEXT,
    materialized_event_id TEXT,
    recipient TEXT,
    correlation_id TEXT,
    safe_error BLOB,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    CHECK ((inner_event_json IS NULL) = (gift_wrap_event_json IS NULL)),
    CHECK ((inner_event_json IS NULL) = (request_event_id IS NULL)),
    CHECK ((inner_event_json IS NULL) = (published_event_id IS NULL))
) STRICT;

CREATE TABLE automation_rebases (
    action_key TEXT NOT NULL,
    ordinal INTEGER NOT NULL,
    previous_action_json BLOB NOT NULL,
    replacement_action_json BLOB NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (action_key, ordinal),
    FOREIGN KEY (action_key) REFERENCES automation_actions(action_key) ON DELETE RESTRICT
) STRICT;

CREATE INDEX automation_actions_state_updated ON automation_actions(state, updated_at, action_key);
