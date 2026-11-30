package cliflag

import (
	"context"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
)

// Option configures a cliflag Provider during construction.
type Option func(*Provider)

// WithPriority overrides the default priority (contracts.PriorityCLI).
func WithPriority(prio int) Option { return func(p *Provider) { p.priority = prio } }

// Provider exposes explicitly set flags at PriorityCLI. Exclude parser defaults so they cannot
// override configured file or environment values.
type Provider struct {
	data     map[string]any
	priority int
}

// New deep-clones data and wraps explicitly set flags at [contracts.PriorityCLI].
// Use [FromStdFlag] or integrations/cli/pflag.FromChanged to exclude parser defaults.
func New(data map[string]any, opts ...Option) *Provider {
	cloned := confmap.DeepClone(data)
	if cloned == nil {
		cloned = map[string]any{}
	}
	p := &Provider{data: cloned, priority: contracts.PriorityCLI}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Name implements Provider.
func (p *Provider) Name() string { return "cli" }

// Describe implements contracts.Describer.
func (p *Provider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

// Load implements contracts.Provider.
func (p *Provider) Load(_ context.Context) (contracts.Snapshot, error) {
	return contracts.Snapshot{Map: confmap.DeepClone(p.data), Owned: true}, nil
}
