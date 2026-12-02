package migrations

import "embed"

// FS holds embedded SQLite Goose migrations.
//
//go:embed *.sql
var FS embed.FS
