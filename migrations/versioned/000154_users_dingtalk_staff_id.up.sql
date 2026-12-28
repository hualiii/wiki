-- 钉钉企业内部应用机器人的 1:1 推送需要每个用户的钉钉 userid（staffId）。
-- 用户通过钉钉登录时由回调持久化。
ALTER TABLE users ADD COLUMN IF NOT EXISTS dingtalk_staff_id VARCHAR(64) DEFAULT NULL;
CREATE INDEX IF NOT EXISTS idx_users_dingtalk_staff_id ON users (dingtalk_staff_id) WHERE dingtalk_staff_id IS NOT NULL;
