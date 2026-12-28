-- Content approval flag per knowledge base. Existing KBs upgrade to disabled,
-- which keeps pre-upgrade behaviour identical.
ALTER TABLE knowledge_bases ADD COLUMN IF NOT EXISTS approval_enabled BOOLEAN NOT NULL DEFAULT FALSE;
