-- Fork extension migration (PostgreSQL): PixLab knowledge spaces (G1 contract §3).
--
-- Independent of upstream's migrations/versioned numbering: this chain is
-- tracked in schema_migrations_ext and always runs after the upstream chain has
-- reached its own head. It creates only fork-owned objects:
--
--   pixlab_public_source_bindings - maps a PixLab logical public source
--       (`pub_<12 hex>`) to the physical knowledge base that stores its
--       documents, plus the cross-tenant organization share state. Browser
--       requests only ever see source_ref; physical KB/tenant IDs stay here.
--   answer_source_lineage - per-assistant-message record of the knowledge
--       sources that generated it, used to re-authorize history after a
--       scope change (contract §6.3).

CREATE TABLE IF NOT EXISTS pixlab_public_source_bindings (
    source_ref VARCHAR(64) PRIMARY KEY,
    host VARCHAR(32) NOT NULL,
    organization_id VARCHAR(64) NOT NULL,
    label VARCHAR(255) NOT NULL DEFAULT '',
    tenant_id BIGINT NOT NULL,
    knowledge_base_id VARCHAR(64) NOT NULL UNIQUE,
    share_state VARCHAR(24) NOT NULL DEFAULT 'same_tenant',
    share_organization_id VARCHAR(36) DEFAULT NULL,
    operation_id VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_tenant
    ON pixlab_public_source_bindings (tenant_id);
CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_org
    ON pixlab_public_source_bindings (organization_id);
CREATE INDEX IF NOT EXISTS idx_pixlab_public_source_bindings_status
    ON pixlab_public_source_bindings (status);

CREATE TABLE IF NOT EXISTS answer_source_lineage (
    id VARCHAR(36) PRIMARY KEY,
    host VARCHAR(32) NOT NULL,
    organization_id VARCHAR(64) NOT NULL,
    project_code VARCHAR(64) NOT NULL,
    tenant_id BIGINT NOT NULL,
    session_id VARCHAR(36) NOT NULL,
    message_id VARCHAR(36) NOT NULL,
    user_id VARCHAR(255) NOT NULL,
    scope_revision INTEGER NOT NULL,
    source_kinds VARCHAR(32) NOT NULL DEFAULT '',
    public_source_refs_json TEXT NOT NULL DEFAULT '[]',
    dependencies_json TEXT NOT NULL DEFAULT '[]',
    failed_sources_json TEXT NOT NULL DEFAULT '[]',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_answer_source_lineage_message
    ON answer_source_lineage (message_id);
CREATE INDEX IF NOT EXISTS ix_answer_source_lineage_session
    ON answer_source_lineage (session_id);

COMMENT ON TABLE pixlab_public_source_bindings IS
    'Server-managed mapping from a PixLab public source to one WeKnora tenant, knowledge base and organization share';
COMMENT ON TABLE answer_source_lineage IS
    'Knowledge sources that generated one assistant message, for scope re-authorization';
