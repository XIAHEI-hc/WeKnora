-- Fork extension migration (PostgreSQL): revert the host-bridge workbench.
DROP INDEX IF EXISTS idx_sessions_pixlab_scope;
ALTER TABLE sessions DROP COLUMN IF EXISTS pixlab_project_code;
DROP TABLE IF EXISTS pixlab_project_bindings;
