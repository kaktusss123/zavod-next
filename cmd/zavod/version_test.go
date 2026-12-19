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

	want := fmt.Sprintf("zavod %s (commit=%s built=%s)\n", info.Version, info.Commit, info.BuiltAt)
	for _, name := range []string{"version", "--version"} {
		stdout.Reset()
		if err := run(ctx, []string{name}, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
		if got := stdout.String(); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}

	stdout.Reset()
	if err := run(ctx, []string{"version", "--json"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, hasSchema := raw["schemaVersion"]; hasSchema {
		t.Fatalf("version --json must omit schemaVersion unless --schema is passed: %s", stdout.String())
	}
	var got buildinfo.Info
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got != info {
		t.Fatalf("version --json = %+v, want %+v", got, info)
	}

	stdout.Reset()
	if err := run(ctx, []string{"version", "--json", "--schema"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var gotWithSchema buildinfo.Info
	if err := json.Unmarshal(stdout.Bytes(), &gotWithSchema); err != nil {
		t.Fatal(err)
	}
	wantJSON := info
	wantJSON.SchemaVersion = migrations.LatestVersion()
	if gotWithSchema != wantJSON || gotWithSchema.SchemaVersion < 21 {
		t.Fatalf("version --json --schema = %+v, want %+v", gotWithSchema, wantJSON)
	}
}
