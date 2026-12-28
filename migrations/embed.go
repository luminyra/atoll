// Package migrations embeds Atoll's numbered PostgreSQL migrations.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed *.sql
var files embed.FS

// FS returns the numbered migrations in the root of a read-only filesystem.
func FS() fs.FS { return files }
