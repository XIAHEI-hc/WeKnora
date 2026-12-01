package database

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/stretchr/testify/require"
)

// TestMigrationExtKnowledgeSpacesSchema is the presence + shape test for the
// G1 §3 extension migration. It runs the real extension chain on a fresh SQLite
// database, asserts the contract columns/indexes exist, writes a binding row,
// and then verifies 000002 rolls back independently of 000001.
func TestMigrationExtKnowledgeSpacesSchema(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "knowledge-spaces.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)

	require.True(t, sqliteTableExists(t, db, "pixlab_public_source_bindings"),
		"000002 must create pixlab_public_source_bindings")
	require.True(t, sqliteTableExists(t, db, "answer_source_lineage"),
		"000002 must create answer_source_lineage")
	// 000001 objects survive the new migration.
	require.True(t, sqliteTableExists(t, db, "pixlab_project_bindings"))

	for _, column := range []string{
		"source_ref", "host", "organization_id", "label", "tenant_id",
		"knowledge_base_id", "share_state", "share_organization_id",
		"operation_id", "status", "revision", "created_at", "updated_at",
	} {
		require.True(t, sqliteColumnExists(t, db, "pixlab_public_source_bindings", column),
			"pixlab_public_source_bindings.%s must exist", column)
	}
	for _, column := range []string{
		"id", "host", "organization_id", "project_code", "tenant_id",
		"session_id", "message_id", "user_id", "scope_revision",
		"source_kinds", "public_source_refs_json", "dependencies_json",
		"failed_sources_json", "created_at",
	} {
		require.True(t, sqliteColumnExists(t, db, "answer_source_lineage", column),
			"answer_source_lineage.%s must exist", column)
	}
	require.True(t, sqliteIndexExists(t, db, "uq_answer_source_lineage_message"))
	require.True(t, sqliteIndexExists(t, db, "ix_answer_source_lineage_session"))

	require.Equal(t, 2, extensionMigrationVersion(t, dbPath),
		"the knowledge-spaces migration is extension version 2")

	// The contract defaults and the unique physical-KB constraint hold.
	insertBinding := `INSERT INTO pixlab_public_source_bindings
		(source_ref, host, organization_id, label, tenant_id, knowledge_base_id) VALUES (?, ?, ?, ?, ?, ?)`
	_, err := db.Exec(insertBinding, "pub_ab12cd34ef56", "pixlab", "org-pixlab-default", "研发交付规范", 10000, "kb-public-1")
	require.NoError(t, err)

	var shareState, status string
	var revision int
	require.NoError(t, db.QueryRow(
		`SELECT share_state, status, revision FROM pixlab_public_source_bindings WHERE source_ref = 'pub_ab12cd34ef56'`,
	).Scan(&shareState, &status, &revision))
	require.Equal(t, "same_tenant", shareState)
	require.Equal(t, "active", status)
	require.Equal(t, 1, revision)

	_, err = db.Exec(insertBinding, "pub_ffeeddccbbaa", "pixlab", "org-pixlab-default", "other", 10000, "kb-public-1")
	require.Error(t, err, "knowledge_base_id must be unique across public source bindings")

	// answer_source_lineage rejects a second row for one message.
	insertLineage := `INSERT INTO answer_source_lineage
		(id, host, organization_id, project_code, tenant_id, session_id, message_id, user_id, scope_revision)
		VALUES (?, 'pixlab', 'org-pixlab-default', 'A', 10000, 'sess-1', ?, 'pixlab:user-1', 1)`
	_, err = db.Exec(insertLineage, "lineage-1", "msg-1")
	require.NoError(t, err)
	_, err = db.Exec(insertLineage, "lineage-2", "msg-1")
	require.Error(t, err, "answer_source_lineage.message_id must be unique")

	// Roll 000002 back only; the 000001 workbench schema must stay.
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{MigrationsTable: extMigrationsTable})
	require.NoError(t, err)
	ext, err := migrate.NewWithDatabaseInstance("file://migrations/ext/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	defer func() { _, _ = ext.Close() }()

	require.NoError(t, ext.Steps(-1))
	require.Equal(t, 1, extensionMigrationVersion(t, dbPath))
	require.False(t, sqliteTableExists(t, db, "pixlab_public_source_bindings"))
	require.False(t, sqliteTableExists(t, db, "answer_source_lineage"))
	require.True(t, sqliteTableExists(t, db, "pixlab_project_bindings"),
		"rolling back 000002 must not touch the 000001 workbench schema")

	var mainVersion int
	require.NoError(t, db.QueryRow("SELECT version FROM schema_migrations").Scan(&mainVersion))
	require.Equal(t, expectedSQLiteMigrationVersion, mainVersion,
		"the extension chain never moves the upstream chain")
}

// TestMigrationExtKnowledgeSpacesDownAndUp is the idempotent upgrade test: a
// database already at extension version 2 upgrades to a no-op and can be
// rewound/reapplied without leaving a dirty version.
func TestMigrationExtKnowledgeSpacesDownAndUp(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "knowledge-spaces-cycle.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{MigrationsTable: extMigrationsTable})
	require.NoError(t, err)
	ext, err := migrate.NewWithDatabaseInstance("file://migrations/ext/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	defer func() { _, _ = ext.Close() }()

	require.Equal(t, 2, extensionMigrationVersion(t, dbPath))

	require.NoError(t, ext.Steps(-1))
	require.Equal(t, 1, extensionMigrationVersion(t, dbPath))
	require.NoError(t, ext.Steps(1))
	require.Equal(t, 2, extensionMigrationVersion(t, dbPath))
	require.True(t, sqliteTableExists(t, db, "pixlab_public_source_bindings"))
}
