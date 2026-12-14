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
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: zavod version [--json]")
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
	info.SchemaVersion = migrations.LatestVersion()
	if *asJSON {
		return json.NewEncoder(stdout).Encode(info)
	}
	_, err := fmt.Fprintf(stdout, "zavod %s (commit=%s built=%s)\n", info.Version, info.Commit, info.BuiltAt)
	return err
}
