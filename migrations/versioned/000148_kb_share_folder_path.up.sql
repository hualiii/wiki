-- Knowledge base shares gain an optional folder scope: a share record with a
-- non-empty folder_path grants only that folder plus its descendant folders;
-- NULL keeps the historical whole-knowledge-base semantics. The column is
-- nullable so existing shares stay whole-KB grants without a backfill.
ALTER TABLE kb_shares ADD COLUMN IF NOT EXISTS folder_path VARCHAR(1024);
