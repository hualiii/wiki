-- Content approval flag per knowledge base. Existing KBs upgrade to disabled.
ALTER TABLE knowledge_bases ADD COLUMN approval_enabled BOOLEAN NOT NULL DEFAULT FALSE;
