package migrations

import (
	"embed"
	"io/fs"
	"strconv"
	"strings"
	"sync"
)

// FS holds embedded SQLite Goose migrations.
//
//go:embed *.sql
var FS embed.FS

var (
	latestOnce    sync.Once
	latestVersion int64
)

// LatestVersion returns the highest numeric migration prefix embedded in FS.
func LatestVersion() int64 {
	latestOnce.Do(func() {
		entries, err := fs.ReadDir(FS, ".")
		if err != nil {
			return
		}
		var maxVer int64
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
				continue
			}
			prefix, _, ok := strings.Cut(entry.Name(), "_")
			if !ok {
				continue
			}
			v, err := strconv.ParseInt(prefix, 10, 64)
			if err != nil || v <= maxVer {
				continue
			}
			maxVer = v
		}
		latestVersion = maxVer
	})
	return latestVersion
}
