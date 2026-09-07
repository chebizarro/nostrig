package sqlite

import (
	"context"
	"database/sql"

	"github.com/chebizarro/nostrig/internal/indexstore"

	"github.com/chebizarro/nostrig/internal/indexstore/sqlcore"
)

// The migration tests predate the SQLite/PostgreSQL dialect split and exercise
// the runner directly. These shims keep them pointed at the same behavior
// through the shared core, so the SQLite migration contract is still asserted
// against the code that actually runs it.

type migration = sqlcore.Migration

func applyMigrations(ctx context.Context, db *sql.DB, migrations []migration, modes ...sqlcore.SearchMode) error {
	return sqlcore.ApplyMigrations(ctx, db, dialect{}, migrations, modes...)
}

func schemaVersion(ctx context.Context, q sqlcore.Queryer) (int, error) {
	return sqlcore.SchemaVersionOf(ctx, sqlcore.Wrap(q, dialect{}))
}

func generationScopedProjectionTables() []string {
	return sqlcore.GenerationScopedProjectionTables()
}

func nullableBytes(input []byte) any { return sqlcore.NullableBytes(input) }
func nullableInt32(input *int32) any { return sqlcore.NullableInt32(input) }
func nullableInt64(input *int64) any { return sqlcore.NullableInt64(input) }

func generationRecord(ctx context.Context, q sqlcore.Queryer, repository, generationID string) (indexstore.GenerationRecord, bool, error) {
	return sqlcore.GenerationRecord(ctx, sqlcore.Wrap(q, dialect{}), repository, generationID)
}
