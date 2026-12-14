package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kaktusss123/zavod-next/internal/buildinfo"
	"github.com/kaktusss123/zavod-next/migrations"
)

func runVersion(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("version", flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool("json", false, "Print build metadata as JSON")
	withSchema := flags.Bool("schema", false, "Include latest embedded DB schema version")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod version [--json] [--schema]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %q", flags.Args())
	}

	info := buildinfo.Current()
	if *withSchema {
		info.SchemaVersion = migrations.LatestVersion()
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(info)
	}
	if *withSchema {
		_, err := fmt.Fprintf(stdout, "zavod %s (commit=%s built=%s schema=%d)\n", info.Version, info.Commit, info.BuiltAt, info.SchemaVersion)
		return err
	}
	_, err := fmt.Fprintf(stdout, "zavod %s (commit=%s built=%s)\n", info.Version, info.Commit, info.BuiltAt)
	return err
}
