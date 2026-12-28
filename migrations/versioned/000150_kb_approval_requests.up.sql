-- One deferred content-change command per row. Pending requests never touch
-- the formal Knowledge/Chunk/Vector tables; the approval executor replays the
-- recorded parameters through the normal write paths after a review.
CREATE TABLE kb_approval_requests (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    knowledge_base_id VARCHAR(36) NOT NULL,
    batch_id VARCHAR(36),
    operation VARCHAR(32) NOT NULL,
    status VARCHAR(24) NOT NULL DEFAULT 'pending',
    source VARCHAR(32) NOT NULL DEFAULT '',
    applicant_user_id VARCHAR(36) NOT NULL,
    applicant_tenant_id BIGINT NOT NULL,
    target_knowledge_id VARCHAR(36),
    target_title_snapshot VARCHAR(512) NOT NULL DEFAULT '',
    folder_path VARCHAR(1024) NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    payload JSONB NOT NULL DEFAULT '{}',
    before_snapshot JSONB,
    base_updated_at TIMESTAMPTZ,
    base_content_hash VARCHAR(128) NOT NULL DEFAULT '',
    base_chunk_revision INTEGER,
    reviewer_user_id VARCHAR(36) NOT NULL DEFAULT '',
    review_comment TEXT NOT NULL DEFAULT '',
    reviewed_at TIMESTAMPTZ,
    applied_at TIMESTAMPTZ,
    failed_at TIMESTAMPTZ,
    result_knowledge_id VARCHAR(36) NOT NULL DEFAULT '',
    failure_code VARCHAR(64) NOT NULL DEFAULT '',
    failure_message TEXT NOT NULL DEFAULT '',
    due_at TIMESTAMPTZ,
    reminded_at TIMESTAMPTZ,
    idempotency_key VARCHAR(128),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_approval_kb_status ON kb_approval_requests (knowledge_base_id, status, created_at);
CREATE INDEX idx_approval_applicant ON kb_approval_requests (applicant_user_id, status, created_at);
CREATE INDEX idx_approval_target ON kb_approval_requests (target_knowledge_id, status);
CREATE INDEX idx_approval_tenant_status ON kb_approval_requests (tenant_id, status);
CREATE UNIQUE INDEX idx_approval_idempotency ON kb_approval_requests (idempotency_key) WHERE idempotency_key IS NOT NULL AND idempotency_key <> '';
