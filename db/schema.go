// Package db embeds the bootstrap schema shared by the migration command and tests.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
)

//go:embed schema.sql
var schema string

// Apply creates the schema in an empty database. It is deliberately not a
// destructive reset or an incremental migration of an existing schema.
func Apply(ctx context.Context, conn *sql.DB) error {
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply bootstrap schema: %w", err)
	}
	return nil
}
