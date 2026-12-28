-- Staged binaries for pending approvals. Files live in the tenant storage
-- backend under the {tenant}/exports/ namespace, never in the payload JSON.
CREATE TABLE kb_approval_attachments (
    id VARCHAR(36) PRIMARY KEY,
    request_id VARCHAR(36) NOT NULL REFERENCES kb_approval_requests(id) ON DELETE CASCADE,
    original_filename VARCHAR(512) NOT NULL DEFAULT '',
    storage_key VARCHAR(1024) NOT NULL,
    mime_type VARCHAR(128) NOT NULL DEFAULT '',
    size_bytes BIGINT NOT NULL DEFAULT 0,
    sha256 VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_approval_attachment_request ON kb_approval_attachments (request_id);
