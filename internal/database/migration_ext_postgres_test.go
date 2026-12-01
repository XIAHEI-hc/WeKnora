package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/stretchr/testify/require"
)

// legacyForkVersionedRoot builds a PostgreSQL migration root in the state a
// pre-v0.9.1 fork deployment was migrated into: upstream 000001..000114 plus
// the fork's own 000115/000116.
func legacyForkVersionedRoot(t *testing.T, repoRoot string) string {
	t.Helper()
	dest := t.TempDir()
	srcDir := filepath.Join(repoRoot, "migrations", "versioned")
	destDir := filepath.Join(dest, "migrations", "versioned")
	require.NoError(t, os.MkdirAll(destDir, 0o755))

	entries, err := os.ReadDir(srcDir)
	require.NoError(t, err)
	copied := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		var version int
		_, scanErr := fmtSscanf(name, &version)
		require.NoError(t, scanErr, "versioned migration filename %s", name)
		if version > 114 {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(srcDir, name))
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(destDir, name), data, 0o600))
		copied++
	}
	require.Greater(t, copied, 0)

	legacyDir := filepath.Join(repoRoot, "internal", "database", "testdata", "fork-legacy", "versioned")
	legacyEntries, err := os.ReadDir(legacyDir)
	require.NoError(t, err)
	for _, entry := range legacyEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(legacyDir, entry.Name()))
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(destDir, entry.Name()), data, 0o600))
	}
	return dest
}

// fmtSscanf reads the numeric prefix of a migration file name.
func fmtSscanf(name string, version *int) (int, error) {
	digits := 0
	for digits < len(name) && name[digits] >= '0' && name[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return 0, os.ErrInvalid
	}
	value := 0
	for _, char := range name[:digits] {
		value = value*10 + int(char-'0')
	}
	*version = value
	return 1, nil
}

func resetPostgresSchema(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;`)
	require.NoError(t, err)
}

func postgresExtensionVersion(t *testing.T, dsn string) int {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var version int
	require.NoError(t, db.QueryRow(`SELECT version FROM schema_migrations_ext`).Scan(&version))
	var dirty bool
	require.NoError(t, db.QueryRow(`SELECT dirty FROM schema_migrations_ext`).Scan(&dirty))
	require.False(t, dirty)
	return version
}

// TestPostgresForkLegacyUpgradeReplaysConsumedUpstreamMigrations is the
// PostgreSQL counterpart of the SQLite regression test. It runs against the
// deployment's ParadeDB image (see scripts/migration-drill.ps1), so the
// pg_search half of upstream 000115 executes for real.
func TestPostgresForkLegacyUpgradeReplaysConsumedUpstreamMigrations(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_MIGRATION_TEST_POSTGRES_DSN to run PostgreSQL migration tests")
	}
	repoRoot := sqliteRepoRoot(t)

	legacyRoot := legacyForkVersionedRoot(t, repoRoot)
	chdirAndRestore(t, legacyRoot)
	resetPostgresSchema(t, dsn)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))

	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var version int
	require.NoError(t, db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version))
	require.Equal(t, 116, version, "the legacy fork stopped at its own 000116")

	// State an existing deployment carries: a bound project, a workbench
	// session, a long host principal in the audit trail, and a smart-reasoning
	// agent whose empty tool list still meant "the defaults".
	_, err = db.Exec(`INSERT INTO tenants (id, name, business)
		VALUES (1, 'legacy', 'migration-drill') ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = db.Exec(
		`INSERT INTO pixlab_project_bindings (project_code, project_name, tenant_id, knowledge_base_id, agent_id, status)
		 VALUES ('WK-E2E-20261005', 'E2E project', 1, 'kb-legacy-1', 'agent-legacy-1', 'active')`)
	require.NoError(t, err)
	_, err = db.Exec(
		`INSERT INTO sessions (id, tenant_id, user_id, pixlab_project_code)
		 VALUES ('sess-legacy-1', 1, 'pixlab:user-1', 'WK-E2E-20261005')`)
	require.NoError(t, err)
	longPrincipal := "memorylab:" + strings.Repeat("u", 80)
	_, err = db.Exec(
		`INSERT INTO audit_logs (tenant_id, actor_user_id, action, outcome, details)
		 VALUES (1, $1, 'chat.ask', 'success', '{}'::jsonb)`, longPrincipal)
	require.NoError(t, err)
	_, err = db.Exec(
		`INSERT INTO custom_agents (id, name, tenant_id, config)
		 VALUES ('agent-empty-tools', 'empty tools', 1, '{"agent_mode":"smart-reasoning","allowed_tools":[]}'::jsonb)`)
	require.NoError(t, err)

	chdirAndRestore(t, repoRoot)
	require.NoError(t, RunMigrationsWithOptions(dsn, MigrationOptions{}))

	require.NoError(t, db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version))
	require.Equal(t, 137, version, "the upstream chain must reach its head after the replay")

	// Upstream 000116 rewrote the empty tool list of the legacy agent.
	var tools string
	require.NoError(t, db.QueryRow(`SELECT config->>'allowed_tools' FROM custom_agents WHERE id = 'agent-empty-tools'`).Scan(&tools))
	require.NotEqual(t, "[]", tools, "upstream 000116 must rewrite an empty allowed_tools list")
	require.Contains(t, tools, "search_knowledge")

	// The fork column stays wide enough for host principals in the audit trail.
	var actorWidth, targetWidth int
	require.NoError(t, db.QueryRow(`
		SELECT character_maximum_length FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'audit_logs' AND column_name = 'actor_user_id'`).Scan(&actorWidth))
	require.NoError(t, db.QueryRow(`
		SELECT character_maximum_length FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'audit_logs' AND column_name = 'target_user_id'`).Scan(&targetWidth))
	require.Equal(t, 512, actorWidth)
	require.Equal(t, 512, targetWidth)
	var preservedPrincipal string
	require.NoError(t, db.QueryRow(`SELECT actor_user_id FROM audit_logs WHERE tenant_id = 1`).Scan(&preservedPrincipal))
	require.Equal(t, longPrincipal, preservedPrincipal)

	// Data and fork schema survived the rewind.
	var projectName string
	require.NoError(t, db.QueryRow(
		`SELECT project_name FROM pixlab_project_bindings WHERE project_code = 'WK-E2E-20261005'`).Scan(&projectName))
	require.Equal(t, "E2E project", projectName)
	var sessionProject string
	require.NoError(t, db.QueryRow(
		`SELECT pixlab_project_code FROM sessions WHERE id = 'sess-legacy-1'`).Scan(&sessionProject))
	require.Equal(t, "WK-E2E-20261005", sessionProject)
	require.Equal(t, 2, postgresExtensionVersion(t, dsn))

	// Rolling the fork chain back leaves the upstream schema intact.
	ext, err := migrate.New("file://migrations/ext/versioned", extDSN(t, dsn))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = ext.Close() })
	require.NoError(t, ext.Down())
	var remaining int
	require.NoError(t, db.QueryRow(`
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = 'pixlab_project_bindings'`).Scan(&remaining))
	require.Zero(t, remaining)
	var columnRemaining int
	require.NoError(t, db.QueryRow(`
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'sessions' AND column_name = 'pixlab_project_code'`).Scan(&columnRemaining))
	require.Zero(t, columnRemaining)
	require.NoError(t, db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version))
	require.Equal(t, 137, version, "rolling back the fork chain must not move the upstream chain")
}

// extDSN points the extension chain at its own version table.
func extDSN(t *testing.T, dsn string) string {
	t.Helper()
	value, err := withMigrationsTable(dsn, extMigrationsTable)
	require.NoError(t, err)
	return value
}
