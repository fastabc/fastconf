// Package cli shares command-line flags and manager setup across FastConf binaries.
// RegisterFlags registers common flags; NewManager starts a Manager from them.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/dotenv"
	"github.com/fastabc/fastconf/providers/env"
	"github.com/fastabc/fastconf/providers/source"
)

// DefaultSecretPaths masks common credential keys in map-typed CLI snapshots.
var DefaultSecretPaths = []string{
	"**.password", "**.passwd", "**.secret", "**.token",
	"**.api_key", "**.apikey", "**.private_key",
}

// Flags is the canonical FastConf CLI flag set shared by fastconfd and
// fastconfctl (and any future binary). Each sub-command embeds one of
// these inside its own flag.FlagSet via RegisterFlags.
type Flags struct {
	Unredacted bool
	Dir        string
	Profile    string
	BaseOnly   bool
	Strict     bool
	Providers  ProviderFlags
}

// ProviderFlags is a repeatable "-provider name=value" flag. Value may
// be a JSON object (decoded into a map) or a plain string (wrapped as
// {"value": s}). Apply converts the collected specs into
// fastconf.Options on demand.
type ProviderFlags []string

// String implements flag.Value.
func (p *ProviderFlags) String() string { return fmt.Sprintf("%v", *p) }

// Set implements flag.Value.
func (p *ProviderFlags) Set(v string) error {
	*p = append(*p, v)
	return nil
}

// RegisterFlags registers the shared FastConf flags for fastconfctl on fs.
func RegisterFlags(fs *flag.FlagSet, f *Flags) {
	RegisterSourceFlags(fs, f)
	RegisterProfileFlag(fs, f)
}

// RegisterLoadFlags selects inputs for validate and fastconfd without an output flag.
func RegisterLoadFlags(fs *flag.FlagSet, f *Flags) {
	registerInputs(fs, f)
	RegisterProfileFlag(fs, f)
}

// RegisterProfileFlag registers the -profile flag.
func RegisterProfileFlag(fs *flag.FlagSet, f *Flags) {
	fs.StringVar(&f.Profile, "profile", "", "overlay profile (empty = base only or via $APP_PROFILE)")
}

// RegisterSourceFlags leaves profile selection to the command.
func RegisterSourceFlags(fs *flag.FlagSet, f *Flags) {
	registerInputs(fs, f)
	fs.BoolVar(&f.Unredacted, "unredacted", false, "show plaintext secrets in fastconfctl output")
}

func registerInputs(fs *flag.FlagSet, f *Flags) {
	fs.StringVar(&f.Dir, "dir", fastconf.DefaultDir, "configuration root directory")
	fs.BoolVar(&f.Strict, "strict", false, "strict overlay/merge: unknown file extensions and merge type conflicts fail (does not reject misspelled config keys)")
	fs.Var(&f.Providers, "provider", "name=value provider spec (repeatable; value may be a JSON object)")
}

// NewManager starts a fastconf.Manager[T] from f plus extra options.
func NewManager[T any](ctx context.Context, f Flags, extra ...fastconf.Option) (*fastconf.Manager[T], error) {
	opts, err := f.Options(extra...)
	if err != nil {
		return nil, err
	}
	mgr, err := fastconf.New[T](ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("cli: load config: %w", err)
	}
	return mgr, nil
}

// Options assembles the fastconf options selected by f, followed by extra.
func (f Flags) Options(extra ...fastconf.Option) ([]fastconf.Option, error) {
	if f.BaseOnly && f.Profile != "" {
		return nil, errors.New("cli: base-only and profile cannot both be set")
	}
	opts := []fastconf.Option{
		fastconf.WithDir(f.Dir),
		fastconf.WithSecretPaths(DefaultSecretPaths...),
	}
	if f.Strict {
		opts = append(opts, fastconf.WithStrictMerge())
	}
	if f.BaseOnly {
		opts = append(opts, fastconf.WithBaseOnly())
	} else if f.Profile != "" {
		opts = append(opts, fastconf.WithProfile(fastconf.Profile{Names: strings.Split(f.Profile, ",")}))
	}
	if err := f.Providers.Apply(&opts); err != nil {
		return nil, err
	}
	return append(opts, extra...), nil
}

// ProviderFactory builds a provider from a "-provider name=value" spec.
// cfg is the decoded JSON value, or {"value": s} for a plain string.
type ProviderFactory func(cfg map[string]any) (contracts.Provider, error)

// Providers maps "-provider" names to factories. Binaries may add entries
// before calling NewManager.
var Providers = map[string]ProviderFactory{
	"env": func(cfg map[string]any) (contracts.Provider, error) {
		if err := checkEnvFields(cfg, false); err != nil {
			return nil, err
		}
		prefix, ok := cfg["prefix"].(string)
		if !ok {
			prefix, _ = cfg["value"].(string)
		}
		return env.New(prefix), nil
	},
	"dotenv": newDotenvProvider,
	"file": func(cfg map[string]any) (contracts.Provider, error) {
		path, _ := cfg["value"].(string)
		if path == "" {
			return nil, errors.New("file provider: path required")
		}
		return source.NewFile(path), nil
	},
}

// A misspelled or non-string prefix must not broaden the provider's scope.
func checkEnvFields(cfg map[string]any, allowPaths bool) error {
	for k, v := range cfg {
		if allowPaths && k == "paths" {
			continue
		}
		if k != "prefix" && k != "value" {
			return fmt.Errorf("unknown field %q", k)
		}
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s must be a string", k)
		}
	}
	return nil
}

func newDotenvProvider(cfg map[string]any) (contracts.Provider, error) {
	if err := checkEnvFields(cfg, true); err != nil {
		return nil, err
	}
	prefix, _ := cfg["prefix"].(string)
	var paths []string
	if raw, ok := cfg["paths"]; ok {
		if _, both := cfg["value"]; both {
			return nil, errors.New("set either paths or value, not both")
		}
		items, ok := raw.([]any)
		if !ok {
			return nil, errors.New("paths must be an array of strings")
		}
		for i, item := range items {
			path, ok := item.(string)
			if !ok || path == "" {
				return nil, fmt.Errorf("paths[%d] must be a non-empty string", i)
			}
			paths = append(paths, path)
		}
	} else if path, _ := cfg["value"].(string); path != "" {
		paths = append(paths, path)
	}
	return dotenv.New(prefix, paths...), nil
}

// Apply converts provider specs to options. A leading brace always denotes a
// JSON object, so a typo cannot turn the configuration into a path or prefix.
func (p ProviderFlags) Apply(opts *[]fastconf.Option) error {
	for _, spec := range p {
		name, cfg, err := parseProviderSpec(spec)
		if err != nil {
			return err
		}
		f, ok := Providers[name]
		if !ok {
			return fmt.Errorf("provider %q: unknown (have %s)", name, strings.Join(slices.Sorted(maps.Keys(Providers)), ", "))
		}
		pr, err := f(cfg)
		if err != nil {
			return fmt.Errorf("provider %q: %w", name, err)
		}
		*opts = append(*opts, fastconf.WithProvider(pr))
	}
	return nil
}

func parseProviderSpec(spec string) (string, map[string]any, error) {
	name, val, hasVal := strings.Cut(spec, "=")
	if name == "" {
		return "", nil, errors.New("provider spec: name must not be empty")
	}
	if !hasVal || val == "" {
		return name, map[string]any{}, nil
	}
	if !strings.HasPrefix(strings.TrimSpace(val), "{") {
		return name, map[string]any{"value": val}, nil
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(val), &cfg); err != nil {
		return "", nil, fmt.Errorf("provider %q: invalid JSON config: %w", name, err)
	}
	return name, cfg, nil
}
