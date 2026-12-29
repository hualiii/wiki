-- 自定义同义词库（空间级全局配置）：同一实体的多种说法存为一个等义词组
-- （如工号/姓名/职务别称，或研发专有名词的不同叫法）。检索时对命中的
-- 同义词做查询扩展，无需重建索引即可生效。
CREATE TABLE IF NOT EXISTS synonym_groups (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    terms JSON NOT NULL,
    description VARCHAR(512) DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_by VARCHAR(36) DEFAULT '',
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_synonym_groups_tenant ON synonym_groups(tenant_id);
