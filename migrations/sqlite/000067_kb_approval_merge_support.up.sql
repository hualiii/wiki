CREATE UNIQUE INDEX IF NOT EXISTS uq_kb_approval_pending_batch
    ON kb_approval_requests (batch_id) WHERE status = 'pending' AND batch_id <> '';

ALTER TABLE kb_approval_attachments ADD COLUMN meta TEXT NOT NULL DEFAULT '{}';
