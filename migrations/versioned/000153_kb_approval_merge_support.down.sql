DROP INDEX IF EXISTS uq_kb_approval_pending_batch;
ALTER TABLE kb_approval_requests DROP COLUMN IF EXISTS reviewer_candidates;
ALTER TABLE kb_approval_attachments DROP COLUMN IF EXISTS meta;
