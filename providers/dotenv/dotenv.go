package dotenv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/envconfig"
	envprovider "github.com/fastabc/fastconf/providers/env"
	"github.com/fastabc/fastconf/providers/support"
)

// Provider loads .env files at PriorityDotEnv with env.DotReplacer by default.
// Later files win; present process keys suppress .env values, even when empty.
// Register env.New to load those values. It never calls os.Setenv; references stay
// literal (use transform.Env or transform.Interpolate). Quoting, export prefixes and comments are defined
// in docs/cookbook/sources/env-replacer.md.
type Provider struct {
	prefix   string
	paths    []string
	priority int
	coerce   bool
	replacer envprovider.KeyReplacer
	root     []string
	lookup   EnvLookup
}

// EnvLookup reports both an env var's value and whether it exists. The boolean is intentionally
// part of the contract so explicit empty values still win over .env fallbacks.
type EnvLookup func(string) (string, bool)

// New loads paths in order, stripping prefix and converting keys with env.DotReplacer. Values
// stay strings unless WithCoerce(true) is set.
func New(prefix string, paths ...string) *Provider {
	return &Provider{
		prefix:   prefix,
		paths:    paths,
		priority: contracts.PriorityDotEnv,
		replacer: envprovider.DotReplacer,
		lookup:   os.LookupEnv,
	}
}

// WithPriority overrides the default priority.
func (p *Provider) WithPriority(prio int) *Provider {
	p.priority = prio
	return p
}

// WithCoerce toggles eager value coercion. See env.Provider.WithCoerce.
func (p *Provider) WithCoerce(on bool) *Provider {
	p.coerce = on
	return p
}

// WithReplacer swaps the key-conversion strategy. Passing nil restores env.DotReplacer.
// See env.Provider.WithReplacer.
func (p *Provider) WithReplacer(r envprovider.KeyReplacer) *Provider {
	if r == nil {
		r = envprovider.DotReplacer
	}
	p.replacer = r
	return p
}

// At grafts the loaded tree under the given dotted path instead of the root of the merged
// configuration. See env.Provider.At.
func (p *Provider) At(path string) *Provider {
	p.root = confmap.Split(path)
	return p
}

// WithLookup swaps the env lookup used to decide whether a process env value suppresses a .env
// fallback. Passing nil restores os.LookupEnv.
func (p *Provider) WithLookup(fn EnvLookup) *Provider {
	if fn == nil {
		fn = os.LookupEnv
	}
	p.lookup = fn
	return p
}

// Name implements Provider.
func (p *Provider) Name() string { return "dotenv:" + strings.Join(p.paths, ",") }

// Describe implements contracts.Describer.
func (p *Provider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority, WatchPaths: p.paths}
}

// Load implements contracts.Provider.
func (p *Provider) Load(ctx context.Context) (contracts.Snapshot, error) {
	m, err := p.loadMap(ctx)
	return contracts.Snapshot{Map: m, Owned: true}, err
}

func (p *Provider) loadMap(_ context.Context) (map[string]any, error) {
	inner := map[string]any{}
	for _, path := range p.paths {
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("fastconf/dotenv: read %q: %w", path, err)
		}
		data, rerr := support.ReadAllMax(f, contracts.DefaultMaxBodyBytes)
		_ = f.Close()
		if rerr != nil {
			return nil, fmt.Errorf("fastconf/dotenv: read %q: %w", path, rerr)
		}
		pairs, err := parseDotEnv(data)
		if err != nil {
			return nil, fmt.Errorf("fastconf/dotenv: parse %q: %w", path, err)
		}
		for _, pair := range pairs {
			// Look up the original key so even an empty process value wins.
			if p.lookup != nil {
				if _, ok := p.lookup(pair.key); ok {
					continue
				}
			}
			envconfig.SetEnvValue(inner, pair.key, pair.value, p.prefix, p.replacer, p.coerce)
		}
	}
	return envconfig.GraftAt(inner, p.root), nil
}

// parseDotEnv parses .env file bytes and returns KEY → raw-string pairs. Keys retain their
// original case; stripping and lowercasing is the caller's responsibility (same as Provider).
func parseDotEnv(data []byte) ([]envPair, error) {
	var out []envPair
	lineno := 0
	for rawLine := range strings.SplitSeq(string(data), "\n") {
		lineno++
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip optional "export " prefix.
		line = strings.TrimPrefix(line, "export ")
		line = strings.TrimSpace(line)

		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			// Lines without '=' are silently ignored (e.g. bare "export KEY").
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if key == "" {
			continue
		}
		raw := line[eq+1:]
		val, err := parseValue(raw)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineno, err)
		}
		out = append(out, envPair{key: key, value: val})
	}
	return out, nil
}

type envPair struct{ key, value string }

// parseValue handles unquoted, single-quoted, and double-quoted values.
func parseValue(s string) (string, error) {
	if len(s) == 0 {
		return "", nil
	}
	switch s[0] {
	case '\'':
		// Single-quoted: no escape processing; must be closed.
		end := strings.Index(s[1:], "'")
		if end < 0 {
			return "", fmt.Errorf("unterminated single-quoted value")
		}
		return s[1 : end+1], nil
	case '"':
		// Double-quoted: process backslash escapes.
		return parseDoubleQuoted(s[1:])
	default:
		// Unquoted: trim trailing whitespace; inline # not stripped.
		return strings.TrimRight(s, " \t"), nil
	}
}

func parseDoubleQuoted(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return b.String(), nil
		}
		if c == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(c)
	}
	return "", fmt.Errorf("unterminated double-quoted value")
}

// AutoPaths returns configDir/.env followed by .env (deduplicated by absolute path); missing files are skipped.
func AutoPaths(configDir string) []string {
	seen := make(map[string]struct{}, 2)
	candidates := make([]string, 0, 2)
	add := func(dir string) {
		if dir == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			abs = filepath.Clean(dir)
		}
		p := filepath.Join(abs, ".env")
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		candidates = append(candidates, p)
	}
	add(configDir)
	if cwd, err := os.Getwd(); err == nil {
		add(cwd)
	}
	return candidates
}
