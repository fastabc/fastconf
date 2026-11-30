package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/cmd/internal/cli"
)

func runDump(args []string) error {
	fs := flag.NewFlagSet("dump", flag.ExitOnError)
	var f cli.Flags
	cli.RegisterFlags(fs, &f)
	pretty := fs.Bool("pretty", true, "indent JSON output")
	format := fs.String("format", "json", "output format: json | yaml | toml")
	_ = fs.Parse(args)
	st, err := loadSnapshot(f)
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "yaml":
		b, err := st.Dump(fastconf.YAML)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(b)
		return err
	case "toml":
		b, err := st.Dump(fastconf.TOML)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(b)
		return err
	case "json":
		enc := json.NewEncoder(os.Stdout)
		if *pretty {
			enc.SetIndent("", "  ")
		}
		return enc.Encode(st.Map())
	default:
		return fmt.Errorf("unsupported format %q (want json, yaml, or toml)", *format)
	}
}
