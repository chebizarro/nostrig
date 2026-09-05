CREATE TABLE origin_links_v4 (
    source_binding TEXT NOT NULL,
    external_id TEXT NOT NULL,
    revision TEXT NOT NULL,
    action_key TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (source_binding, external_id, revision, action_key),
    FOREIGN KEY (action_key) REFERENCES automation_actions(action_key) ON DELETE RESTRICT
) STRICT;

INSERT INTO origin_links_v4(source_binding,external_id,revision,action_key,created_at)
SELECT source_binding,external_id,revision,action_key,created_at FROM origin_links;
DROP TABLE origin_links;
ALTER TABLE origin_links_v4 RENAME TO origin_links;
