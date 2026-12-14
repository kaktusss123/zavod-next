package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/migrations"
)

func TestVersion(t *testing.T) {
	info := buildinfo.Current()
	var stdout, stderr bytes.Buffer
	ctx := context.Background()

	if err := run(ctx, []string{"version"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("zavod %s (commit=%s built=%s)\n", info.Version, info.Commit, info.BuiltAt)
	if got := stdout.String(); got != want {
		t.Fatalf("version = %q, want %q", got, want)
	}

	stdout.Reset()
	if err := run(ctx, []string{"version", "--json"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var got buildinfo.Info
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := info
	wantJSON.SchemaVersion = migrations.LatestVersion()
	if got != wantJSON || got.SchemaVersion < 21 {
		t.Fatalf("version --json = %+v, want %+v", got, wantJSON)
	}
}
