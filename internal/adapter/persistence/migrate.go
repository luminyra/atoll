package persistence

import (
	"context"

	"github.com/luminyra/atoll/migrations"
	"github.com/luminyra/cask"
)

// Migrate applies all embedded SQL migrations to db.
func Migrate(ctx context.Context, db *cask.DB) error {
	return db.Migrate(ctx, migrations.FS())
}
