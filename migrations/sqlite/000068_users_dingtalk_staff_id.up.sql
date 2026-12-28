ALTER TABLE users ADD COLUMN dingtalk_staff_id VARCHAR(64) DEFAULT NULL;
CREATE INDEX IF NOT EXISTS idx_users_dingtalk_staff_id ON users (dingtalk_staff_id);
