DROP INDEX IF EXISTS idx_users_dingtalk_staff_id;
ALTER TABLE users DROP COLUMN IF EXISTS dingtalk_staff_id;
