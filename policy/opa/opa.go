// Package opa adapts prepared Rego policies to fastconf.policy.Policy.
// OPA stays in this optional module; see docs/cookbook/processing/policy.md.
package opa

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/fastabc/fastconf/policy"
	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
)

// Policy[T] is an OPA-backed implementation of policy.Policy[T].
// Each Evaluate call serialises the *T to JSON, binds it to
// input.config, and runs the prepared query. Any "deny[msg]" rule
// that fires becomes a SeverityError Violation.
type Policy[T any] struct {
	name  string
	query rego.PreparedEvalQuery
}

// New compiles the supplied Rego module. The query is fixed at
// `data.fastconf.deny` to keep the public API tiny; users wanting a
// different entry point can wrap NewWithQuery.
func New[T any](name, module string) (*Policy[T], error) {
	return NewWithQuery[T](name, module, "data.fastconf.deny")
}

// NewWithQuery compiles Rego using OPA v1 syntax. The query must yield
// a string or array of strings; each element becomes one Violation. Undefined
// queries produce no violations. Other defined result types return an error.
func NewWithQuery[T any](name, module, query string) (*Policy[T], error) {
	q, err := rego.New(
		rego.SetRegoVersion(ast.RegoV1),
		rego.Query(query),
		rego.Module("policy.rego", module),
	).PrepareForEval(context.Background())
	if err != nil {
		return nil, fmt.Errorf("opa: prepare: %w", err)
	}
	return &Policy[T]{name: name, query: q}, nil
}

func (p *Policy[T]) Name() string { return p.name }

func (p *Policy[T]) Evaluate(ctx context.Context, in policy.Input[T]) ([]policy.Violation, error) {
	raw, err := json.Marshal(in.Config)
	if err != nil {
		return nil, fmt.Errorf("opa: marshal config: %w", err)
	}
	var cfg any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("opa: unmarshal config: %w", err)
	}
	rs, err := p.query.Eval(ctx, rego.EvalInput(map[string]any{
		"config": cfg,
		"reason": in.Reason,
		"tenant": in.Tenant,
	}))
	if err != nil {
		return nil, fmt.Errorf("opa: eval: %w", err)
	}
	var out []policy.Violation
	for _, r := range rs {
		for _, e := range r.Expressions {
			switch v := e.Value.(type) {
			case []any:
				for _, item := range v {
					s, ok := item.(string)
					if !ok {
						return nil, fmt.Errorf("opa: expected denial message string, got %T", item)
					}
					out = append(out, policy.Violation{Rule: p.name, Message: s, Severity: policy.SeverityError})
				}
			case string:
				out = append(out, policy.Violation{Rule: p.name, Message: v, Severity: policy.SeverityError})
			default:
				return nil, fmt.Errorf("opa: expected denial string or collection of strings, got %T", v)
			}
		}
	}
	return out, nil
}
