-- Candidate reviewers captured at submission time so the approval center can
-- show who should handle each request (KB creator + workspace admins).
ALTER TABLE kb_approval_requests ADD COLUMN IF NOT EXISTS reviewer_candidates JSONB NOT NULL DEFAULT '[]';
