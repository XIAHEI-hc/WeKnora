package database

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/Tencent/WeKnora/internal/logger"
)

// Fork-only schema lives in its own migration chain so that upstream releases
// can add migrations without ever colliding with a fork migration number.
//
// Upstream numbers migrations/versioned (PostgreSQL) and migrations/sqlite
// (Lite) with a single shared version table (schema_migrations). The fork used
// to append to those chains, which took 000115/000116 (PostgreSQL) and
// 000034/000035 (SQLite) - exactly the numbers upstream later used for its own
// migrations, so an upgraded database would silently skip them.
//
// The extension chain below:
//   - uses its own version table (schema_migrations_ext),
//   - only ever contains fork-owned objects,
//   - runs after the upstream chain reached its head.
//
// Deployment notes and the rollback procedure live in
// docs/upstream-sync/01-database-upgrade.md.
const (
	extMigrationsTable = "schema_migrations_ext"
	extVersionedPath   = "file://migrations/ext/versioned"
	extSQLitePath      = "file://migrations/ext/sqlite"
)

// forkLegacyReplayBase maps a main-chain version that a fork-only migration
// consumed to the version the upstream chain must be rewound to, so that the
// upstream migrations with those numbers actually run.
//
// The base release of this fork stopped at 000114 (PostgreSQL) and 000033
// (SQLite), and the fork then added 000115/000116 and 000034/000035. Any
// database sitting exactly on one of those four versions was migrated by the
// fork, so upstream's migrations with the same numbers were skipped.
func forkLegacyReplayBase(driver string, version uint) (uint, bool) {
	if driver == "sqlite3" {
		if version == 34 || version == 35 {
			return 33, true
		}
		return 0, false
	}
	if version == 115 || version == 116 {
		return 114, true
	}
	return 0, false
}

func migrationDriver(dsn string, opts MigrationOptions) string {
	if opts.SQLiteDBPath != "" || strings.HasPrefix(dsn, "sqlite3://") {
		return "sqlite3"
	}
	return "postgres"
}

// sqliteDatabasePath returns the on-disk path of a Lite database, or "" when
// the DSN is not SQLite.
func sqliteDatabasePath(dsn string, opts MigrationOptions) string {
	if opts.SQLiteDBPath != "" {
		return opts.SQLiteDBPath
	}
	if rest, ok := strings.CutPrefix(dsn, "sqlite3://"); ok {
		return strings.TrimPrefix(rest, "/")
	}
	return ""
}

// withMigrationsTable adds the golang-migrate table-name parameter to a
// database URL without disturbing any parameter the deployment already set.
func withMigrationsTable(dsn string, table string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse database URL for extension migrations: %w", err)
	}
	query := parsed.Query()
	query.Set("x-migrations-table", table)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// newExtensionMigrate opens the fork extension chain. The returned closer must
// be called by the caller.
func newExtensionMigrate(dsn string, opts MigrationOptions) (*migrate.Migrate, func(), error) {
	if path := sqliteDatabasePath(dsn, opts); path != "" {
		sqlDB, err := sql.Open("sqlite3", path)
		if err != nil {
			return nil, nil, fmt.Errorf("open sqlite database for extension migrations: %w", err)
		}
		driver, err := sqlite3migrate.WithInstance(sqlDB, &sqlite3migrate.Config{
			MigrationsTable: extMigrationsTable,
		})
		if err != nil {
			_ = sqlDB.Close()
			return nil, nil, fmt.Errorf("create sqlite extension migrate driver: %w", err)
		}
		instance, err := migrate.NewWithDatabaseInstance(extSQLitePath, "sqlite3", driver)
		if err != nil {
			_ = sqlDB.Close()
			return nil, nil, fmt.Errorf("create sqlite extension migrate instance: %w", err)
		}
		closer := func() {
			_, _ = instance.Close()
			_ = sqlDB.Close()
		}
		return instance, closer, nil
	}

	tableDSN, err := withMigrationsTable(dsn, extMigrationsTable)
	if err != nil {
		return nil, nil, err
	}
	instance, err := migrate.New(extVersionedPath, tableDSN)
	if err != nil {
		return nil, nil, fmt.Errorf("create extension migrate instance: %w", err)
	}
	return instance, func() {
		_, _ = instance.Close()
	}, nil
}

// extensionMigrationsAvailable reports whether this build ships an extension
// chain. Test fixtures that copy a slice of the upstream migrations into a
// temporary root do not, and must keep working unchanged.
func extensionMigrationsAvailable() bool {
	for _, path := range []string{"migrations/ext/versioned", "migrations/ext/sqlite"} {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// forkLegacySchemaPresent reports whether the database already carries the
// fork tables, which distinguishes "migrated by the fork" from "only the
// version number matches".
func forkLegacySchemaPresent(ctx context.Context, driver string, dsn string, opts MigrationOptions) (bool, error) {
	var (
		db     *sql.DB
		err    error
		query  string
		present bool
	)
	if path := sqliteDatabasePath(dsn, opts); path != "" {
		db, err = sql.Open("sqlite3", path)
		if err != nil {
			return false, fmt.Errorf("open sqlite database to inspect fork schema: %w", err)
		}
		query = `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'pixlab_project_bindings')`
	} else {
		db, err = sql.Open("postgres", dsn)
		if err != nil {
			return false, fmt.Errorf("open postgres database to inspect fork schema: %w", err)
		}
		query = `SELECT EXISTS(SELECT 1 FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_name = 'pixlab_project_bindings')`
	}
	defer func() { _ = db.Close() }()

	if err := db.QueryRowContext(ctx, query).Scan(&present); err != nil {
		return false, fmt.Errorf("inspect fork schema: %w", err)
	}
	return present, nil
}

// adoptForkLegacyVersions rewinds a database migrated by the pre-v0.9.1 fork so
// that the upstream migrations hidden behind the fork's numbers run again.
//
// Without this step an upgraded deployment keeps a schema that is missing
// upstream 000115 (pg_search extension update) and 000116 (agent allowed_tools
// rewrite) - and the Lite equivalents - while reporting the latest version.
func adoptForkLegacyVersions(
	ctx context.Context,
	main *migrate.Migrate,
	dsn string,
	opts MigrationOptions,
	driver string,
	version uint,
) (bool, error) {
	base, ok := forkLegacyReplayBase(driver, version)
	if !ok {
		return false, nil
	}
	if !extensionMigrationsAvailable() {
		return false, fmt.Errorf(
			"database is at fork-only migration %d but this build has no migration/extension chain; "+
				"run the upgrade from the release bundle", version)
	}

	ext, closer, err := newExtensionMigrate(dsn, opts)
	if err != nil {
		return false, err
	}
	defer closer()

	// The version number alone is ambiguous: a database that stopped exactly on
	// this number without the fork tables ran the upstream migrations normally,
	// so nothing was skipped and it must not be rewound.
	hasForkSchema, err := forkLegacySchemaPresent(ctx, driver, dsn, opts)
	if err != nil {
		return false, err
	}
	if !hasForkSchema {
		logger.Infof(ctx,
			"Database is at version %d without the fork workbench tables; treating it as an upstream "+
				"database and leaving the migration chain unchanged", version)
		return false, nil
	}

	extVersion, _, versionErr := ext.Version()
	switch {
	case versionErr == migrate.ErrNilVersion:
		// The fork objects already exist, so record the first extension
		// migration as applied instead of recreating them.
		if forceErr := ext.Force(1); forceErr != nil {
			return false, fmt.Errorf("mark fork extension migration 1 as applied: %w", forceErr)
		}
	case versionErr != nil:
		return false, fmt.Errorf("read extension migration version: %w", versionErr)
	default:
		if extVersion < 1 {
			if forceErr := ext.Force(1); forceErr != nil {
				return false, fmt.Errorf("mark fork extension migration 1 as applied: %w", forceErr)
			}
		}
	}

	if forceErr := main.Force(int(base)); forceErr != nil {
		return false, fmt.Errorf("rewind main migration chain to %d: %w", base, forceErr)
	}

	logger.Warnf(ctx,
		"Database was migrated by the pre-v0.9.1 fork (version %d). Rewound the upstream chain to %d "+
			"so upstream migrations %d..%d run again; fork objects stay in the extension chain.",
		version, base, base+1, base+2)
	return true, nil
}

// runExtensionMigrations applies the fork extension chain on top of the upstream
// chain. It is a no-op for builds that ship no extension migrations.
func runExtensionMigrations(dsn string, opts MigrationOptions) error {
	if !extensionMigrationsAvailable() {
		return nil
	}
	instance, closer, err := newExtensionMigrate(dsn, opts)
	if err != nil {
		return err
	}
	defer closer()

	version, dirty, versionErr := instance.Version()
	switch {
	case versionErr == migrate.ErrNilVersion:
	case versionErr != nil:
		return fmt.Errorf("read extension migration version: %w", versionErr)
	case dirty:
		return fmt.Errorf(
			"extension migrations are in dirty state at version %d; inspect schema_migrations_ext "+
				"and force it to the last successful version before restarting", version)
	}

	if err := instance.Up(); err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("failed to run extension migrations: %w", err)
	}

	after, dirty, err := instance.Version()
	if err != nil && err != migrate.ErrNilVersion {
		return fmt.Errorf("read extension migration version after upgrade: %w", err)
	}
	if dirty {
		return fmt.Errorf("extension migrations are dirty at version %d after upgrade", after)
	}
	logger.Infof(context.Background(), "Fork extension migrations are up to date (version: %d)", after)
	return nil
}
