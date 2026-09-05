ALTER TABLE automation_actions ADD COLUMN resulting_operation_id TEXT;
ALTER TABLE automation_actions ADD COLUMN ack_operation_ids BLOB;
