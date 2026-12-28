-- Folder / multi-select uploads merge into ONE pending request per batch
-- token: enforce a single pending request per batch_id at the DB level so
-- concurrent uploads converge instead of racing into duplicates, and store
-- each file's parameters on its attachment row (append-safe, no payload
-- read-modify-write).
ALTER TABLE kb_approval_requests ADD COLUMN IF NOT EXISTS reviewer_candidates JSONB NOT NULL DEFAULT '[]';
CREATE UNIQUE INDEX IF NOT EXISTS uq_kb_approval_pending_batch
    ON kb_approval_requests (batch_id) WHERE status = 'pending' AND batch_id <> '';

ALTER TABLE kb_approval_attachments ADD COLUMN IF NOT EXISTS meta JSONB NOT NULL DEFAULT '{}';
