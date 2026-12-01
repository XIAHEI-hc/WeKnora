package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/stretchr/testify/require"
)

// legacyForkMigrationRoot builds a migration root in the exact state a
// pre-v0.9.1 fork deployment was migrated into: upstream 000000..000033 plus
// the fork's own 000034/000035, which consumed the numbers upstream later used
// for 000034_mcp_metadata and 000035_agent_allowed_tools_explicit_defaults.
func legacyForkMigrationRoot(t *testing.T, repoRoot string) string {
	t.Helper()
	root := copySQLiteMigrationsThrough(t, repoRoot, 33)
	legacyDir := filepath.Join(repoRoot, "internal", "database", "testdata", "fork-legacy", "sqlite")
	entries, err := os.ReadDir(legacyDir)
	require.NoError(t, err)
	destDir := filepath.Join(root, "migrations", "sqlite")
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(legacyDir, entry.Name()))
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(destDir, entry.Name()), data, 0o600))
	}
	return root
}

func extensionMigrationVersion(t *testing.T, dbPath string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var version int
	require.NoError(t, db.QueryRow("SELECT version FROM schema_migrations_ext").Scan(&version))
	var dirty bool
	require.NoError(t, db.QueryRow("SELECT dirty FROM schema_migrations_ext").Scan(&dirty))
	require.False(t, dirty)
	return version
}

// TestSQLiteForkLegacyUpgradeReplaysConsumedUpstreamMigrations is the
// regression test for the v0.9.1 migration-number collision: a database the
// fork migrated to 000035 must end up with upstream's 000034/000035 objects
// after the upgrade, keep its data, and keep the fork workbench schema.
func TestSQLiteForkLegacyUpgradeReplaysConsumedUpstreamMigrations(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)

	legacyRoot := legacyForkMigrationRoot(t, repoRoot)
	chdirAndRestore(t, legacyRoot)
	dbPath := filepath.Join(t.TempDir(), "fork-legacy.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, 35, version, "the legacy fork stopped at its own 000035")
	require.False(t, dirty)
	require.True(t, sqliteTableExists(t, db, "pixlab_project_bindings"))
	require.False(t, sqliteTableExists(t, db, "mcp_metadata"),
		"upstream 000034 never ran on a fork database")
	require.False(t, sqliteColumnExists(t, db, "mcp_services", "usage_instructions"),
		"upstream 000034 never ran on a fork database")

	// Data an operator would already have: a bound project and a workbench
	// session scoped to it.
	_, err := db.Exec(
		`INSERT INTO pixlab_project_bindings (project_code, project_name, tenant_id, knowledge_base_id, agent_id, status)
		 VALUES ('WK-E2E-20261005', 'E2E project', 1, 'kb-legacy-1', 'agent-legacy-1', 'active')`)
	require.NoError(t, err)
	_, err = db.Exec(
		`INSERT INTO sessions (id, tenant_id, user_id, pixlab_project_code) VALUES ('sess-legacy-1', 1, 'pixlab:user-1', 'WK-E2E-20261005')`)
	require.NoError(t, err)

	// Upgrade with the merged tree.
	chdirAndRestore(t, repoRoot)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db = openSQLiteDB(t, dbPath)
	version, dirty = sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)

	// Upstream migrations hidden behind the fork numbers ran after all.
	require.True(t, sqliteTableExists(t, db, "mcp_metadata"),
		"upstream 000034 must run after the legacy rewind")
	require.True(t, sqliteColumnExists(t, db, "mcp_services", "usage_instructions"),
		"upstream 000034 must add mcp_services.usage_instructions")
	require.True(t, sqliteColumnExists(t, db, "sessions", "owner_auth_source"),
		"upstream 000046 must still apply")

	// Fork schema and data survived, and the extension chain owns it now.
	require.True(t, sqliteTableExists(t, db, "pixlab_project_bindings"))
	require.True(t, sqliteColumnExists(t, db, "sessions", "pixlab_project_code"))
	var projectName, sessionProject, userID string
	require.NoError(t, db.QueryRow(
		`SELECT project_name FROM pixlab_project_bindings WHERE project_code = 'WK-E2E-20261005'`).Scan(&projectName))
	require.Equal(t, "E2E project", projectName)
	require.NoError(t, db.QueryRow(
		`SELECT user_id, pixlab_project_code FROM sessions WHERE id = 'sess-legacy-1'`).Scan(&userID, &sessionProject))
	require.Equal(t, "pixlab:user-1", userID)
	require.Equal(t, "WK-E2E-20261005", sessionProject)

	require.Equal(t, 2, extensionMigrationVersion(t, dbPath),
		"the existing fork schema is recorded as extension migration 1 and 000002 is applied on top")
}

// TestSQLiteUpstreamDatabaseOnForkVersionIsNotRewound guards the other side of
// the ambiguity: a database that stopped on 000034/000035 without the fork
// tables ran the upstream migrations normally, so the upgrade must not rewind
// the chain and replay them.
func TestSQLiteUpstreamDatabaseOnForkVersionIsNotRewound(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)

	// Stop right after upstream 000035.
	partialRoot := copySQLiteMigrationsThrough(t, repoRoot, 35)
	chdirAndRestore(t, partialRoot)
	dbPath := filepath.Join(t.TempDir(), "upstream-35.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)
	version, _ := sqliteMigrationState(t, db)
	require.Equal(t, 35, version)
	require.False(t, sqliteTableExists(t, db, "pixlab_project_bindings"))

	chdirAndRestore(t, repoRoot)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db = openSQLiteDB(t, dbPath)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty, "an upstream database must not be rewound into a duplicate migration")
	// The extension chain still creates the fork objects for this deployment.
	require.True(t, sqliteTableExists(t, db, "pixlab_project_bindings"))
	require.True(t, sqliteColumnExists(t, db, "sessions", "pixlab_project_code"))
	require.True(t, sqliteTableExists(t, db, "pixlab_public_source_bindings"))
	require.Equal(t, 2, extensionMigrationVersion(t, dbPath))
}

// TestExtensionMigrationChainIsIndependent documents the contract the fork
// sync relies on: the extension chain has its own version table, so applying it
// twice is a no-op and upstream versions never move it.
func TestExtensionMigrationChainIsIndependent(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "fresh-ext.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))
	first := extensionMigrationVersion(t, dbPath)
	require.Equal(t, 2, first)

	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))
	require.Equal(t, first, extensionMigrationVersion(t, dbPath))

	// Rewinding the extension chain drops fork objects (both 000002
	// knowledge-space tables and the 000001 workbench objects) and leaves the
	// upstream schema alone, which is the documented rollback path.
	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{MigrationsTable: extMigrationsTable})
	require.NoError(t, err)
	ext, err := migrate.NewWithDatabaseInstance("file://migrations/ext/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	defer func() { _, _ = ext.Close() }()

	// Down() rolls the whole extension chain back: 000002 first, then 000001.
	require.NoError(t, ext.Down())
	require.False(t, sqliteTableExists(t, db, "pixlab_public_source_bindings"))
	require.False(t, sqliteTableExists(t, db, "answer_source_lineage"))
	require.False(t, sqliteTableExists(t, db, "pixlab_project_bindings"))
	require.False(t, sqliteColumnExists(t, db, "sessions", "pixlab_project_code"))
	var mainVersion int
	require.NoError(t, db.QueryRow("SELECT version FROM schema_migrations").Scan(&mainVersion))
	require.Equal(t, expectedSQLiteMigrationVersion, mainVersion,
		"rolling back the fork chain must not touch the upstream chain")
}
