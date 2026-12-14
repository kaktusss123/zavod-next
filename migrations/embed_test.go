package migrations

import "testing"

func TestLatestVersionMatchesEmbeddedMigrations(t *testing.T) {
	t.Parallel()
	if got := LatestVersion(); got < 21 {
		t.Fatalf("LatestVersion() = %d, want >= 21", got)
	}
}
