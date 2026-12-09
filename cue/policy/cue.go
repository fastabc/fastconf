// Package cue adapts a CUE schema to policy.Policy, reporting unification failures
// as SeverityError violations. CUE is confined to its optional module.
package cue

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/fastabc/fastconf/cue/cuelang"
	"github.com/fastabc/fastconf/policy"
)

// Policy[T] runs a CUE schema against the typed config.
type Policy[T any] struct {
	name   string
	schema *cuelang.Schema
}

// New compiles the supplied CUE source. The compiled schema is
// reused safely across concurrent evaluations.
func New[T any](name, source string) (*Policy[T], error) {
	s, err := cuelang.Compile(source)
	if err != nil {
		return nil, fmt.Errorf("cue: %w", err)
	}
	return &Policy[T]{name: name, schema: s}, nil
}

func (p *Policy[T]) Name() string { return p.name }

func (p *Policy[T]) Evaluate(_ context.Context, in policy.Input[T]) ([]policy.Violation, error) {
	raw, err := json.Marshal(in.Config)
	if err != nil {
		return nil, fmt.Errorf("cue: marshal: %w", err)
	}
	if err := p.schema.ValidateJSON(raw); err != nil {
		return []policy.Violation{{ //nolint:nilerr // A schema mismatch is a policy violation, not an evaluation failure.
			Rule:     p.name,
			Message:  err.Error(),
			Severity: policy.SeverityError,
		}}, nil
	}
	return nil, nil
}
