-- Fork extension migration (SQLite / Lite): PixLab knowledge spaces (G1 §3).
--
-- Mirrors migrations/ext/versioned/000002_knowledge_spaces.up.sql. This chain is
-- independent of upstream's migrations/sqlite numbering and is tracked in
-- schema_migrations_ext. Variant mapping per the contract: BIGINT -> INTEGER,
-- TIMESTAMPTZ -> DATETIME, JSON/TEXT -> TEXT.
CREATE TABLE IF NOT EXISTS pixlab_public_source_bindings (
    source_ref TEXT PRIMARY KEY,
    host TEXT NOT NULL,
    organization_id TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL,
    knowledge_base_id TEXT NOT NULL UNIQUE,
    share_state TEXT NOT NULL DEFAULT 'same_tenant',
    share_organization_id TEXT DEFAULT NULL,
    operation_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_tenant
    ON pixlab_public_source_bindings (tenant_id);
CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_org
    ON pixlab_public_source_bindings (organization_id);
CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_status
    ON pixlab_public_source_bindings (status);

CREATE TABLE IF NOT EXISTS answer_source_lineage (
    id TEXT PRIMARY KEY,
    host TEXT NOT NULL,
    organization_id TEXT NOT NULL,
    project_code TEXT NOT NULL,
    tenant_id INTEGER NOT NULL,
    session_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    scope_revision INTEGER NOT NULL,
    source_kinds TEXT NOT NULL DEFAULT '',
    public_source_refs_json TEXT NOT NULL DEFAULT '[]',
    dependencies_json TEXT NOT NULL DEFAULT '[]',
    failed_sources_json TEXT NOT NULL DEFAULT '[]',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_answer_source_lineage_message
    ON answer_source_lineage (message_id);
CREATE INDEX IF NOT EXISTS ix_answer_source_lineage_session
    ON answer_source_lineage (session_id);
