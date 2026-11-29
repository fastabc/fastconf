package fastconf

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/provenance"
	"github.com/fastabc/fastconf/internal/secret"
	"github.com/fastabc/fastconf/internal/typeinfo"
	"github.com/fastabc/fastconf/policy"
)

// --- merge ---

func runMerge[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	pipeline.merged = map[string]any{}
	pipeline.sources = make([]SourceRef, 0, len(pipeline.staged))
	pipeline.origins = provenance.NewIndex(m.opts.Provenance)
	mergeOpt := confmap.Options{Strict: pipeline.strict, AppendSlices: pipeline.appendSlices, MergeKeys: pipeline.mergeKeys}
	for i, l := range pipeline.staged {
		if l.src.Kind == LayerPatch && l.bytes != nil {
			next, err := confmap.ApplyPatch(pipeline.merged, l.bytes)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", fcerr.ErrMerge, l.src.Path, err)
			}
			pipeline.merged = next
			// Attribute only the paths the patch actually names — not the
			// whole merged tree. RecordTree here would tag every leaf as
			// patch-written, corrupting Explain for untouched
			// keys. Guard on origins to keep Off-level reloads walk-free.
			if pipeline.origins != nil {
				paths, perr := confmap.PatchPaths(l.bytes)
				if perr != nil {
					m.opts.Logger.LogAttrs(ctx, slog.LevelDebug, "fastconf patch provenance skipped",
						slog.String("source", l.src.Path), slog.Any("err", perr))
				}
				for _, p := range paths {
					if p != "" {
						pipeline.origins.Record(p, l.src)
					}
				}
			}
		} else {
			data := l.data
			if l.cachedLayer != nil {
				data = l.cachedLayer.cloneTree()
			}
			if i == 0 && data != nil {
				pipeline.merged = data
			} else if err := confmap.Deep(pipeline.merged, data, mergeOpt); err != nil {
				return fmt.Errorf("%w: %s: %w", fcerr.ErrMerge, l.src.Path, err)
			}
			pipeline.origins.RecordTree("", data, l.src)
		}
		pipeline.sources = append(pipeline.sources, l.src)
	}
	return nil
}

// --- transform ---

func runTransform[T any](_ context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	for i, fn := range m.opts.Transforms {
		if err := fn(pipeline.merged); err != nil {
			return fmt.Errorf("%w: transform[%d]: %w", fcerr.ErrTransform, i, err)
		}
	}
	return nil
}

// --- secret ---

func runSecretResolve[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {

	if len(m.opts.SecretResolvers) == 0 {
		return nil
	}
	// One Resolve per reference per reload, keyed by resolver so two
	// resolvers that recognize the same Ref stay independent.
	type cacheKey struct {
		resolver int
		ref      secret.Ref
	}
	resolved := map[cacheKey]string{}
	var firstErr error
	secret.WalkLeafSegments(pipeline.merged, func(segs []string, v string) (string, bool) {
		if firstErr != nil {
			return v, false
		}
		for i, r := range m.opts.SecretResolvers {
			ref, ok := r.Recognize(v)
			if !ok {
				continue
			}
			path := strings.Join(segs, ".")
			key := cacheKey{i, ref}
			plain, ok := resolved[key]
			if !ok {
				var err error
				if plain, err = r.Resolve(ctx, ref); err != nil {
					firstErr = fmt.Errorf("%w: secret %s@%s: %w", fcerr.ErrTransform, ref.Scheme, path, err)
					return v, false
				}
				resolved[key] = plain
			}
			pipeline.resolvedSecrets = append(pipeline.resolvedSecrets, append([]string(nil), segs...))
			if pipeline.origins != nil {
				pipeline.origins.Record(path, SourceRef{Kind: LayerSecret, Path: "secret://" + ref.Scheme, Priority: rankSecretResolved})
			}
			return plain, true
		}
		return v, false
	})
	// Map iteration order is unstable; publication compares path sets, not visit order.
	slices.SortFunc(pipeline.resolvedSecrets, func(a, b []string) int { return slices.Compare(a, b) })
	return firstErr
}

// --- defaults ---

func runTagDefaults[T any](_ context.Context, m *Manager[T], p *pipelineState[T]) error {
	var record func(string, string)
	if p.origins != nil {
		record = func(path, raw string) {
			src := SourceRef{Kind: LayerDefault, Path: "default://tag", Priority: rankTagDefault}
			var value any
			if m.opts.Provenance == provenance.Full {
				value = raw
			}
			p.origins.RecordValue(path, src, value)
		}
	}
	typeinfo.InjectTagDefaults(p.merged, m.tagDefaults, false, record)
	return nil
}

// runTypedHooks rewrites leaves of the merged map to forms that the
// selected decode bridge can assign to *T's fields ("30s" → int64
// nanoseconds for time.Duration, etc). Field selection and hook dispatch are
// precomputed at Manager construction; conversions may still use reflection.
func runTypedHooks[T any](_ context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	if m.typedHookPlan == nil {
		return nil
	}
	if err := m.typedHookPlan.Apply(pipeline.merged); err != nil {
		return fmt.Errorf("%w: typed-hook: %w", fcerr.ErrTransform, err)
	}
	return nil
}

// --- decode ---

func runDecode[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	pipeline.target = new(T)
	mode := m.opts.UnknownFields
	input, err := encodeBridgeInput(pipeline.merged, m.opts.YAMLBridge)
	if err != nil {
		return fmt.Errorf("%w: %w", fcerr.ErrDecode, err)
	}
	defer input.release()
	err = input.decode(pipeline.target, mode != UnknownIgnore)
	if mode == UnknownWarn && isUnknownField(err) {
		m.warnUnknownField(ctx, err)
		pipeline.target = new(T)
		err = input.decode(pipeline.target, false)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", fcerr.ErrDecode, err)
	}
	// Hook results without a wire form (e.g. *url.URL) land after decoding.
	m.typedHookPlan.Assign(pipeline.merged, pipeline.target)
	// Absent-key default tags were injected before decoding; Defaulter supplies
	// computed defaults and runs before validation.
	if d, ok := any(pipeline.target).(Defaulter); ok {
		d.Defaults()
	}
	return nil
}

// --- field-meta ---

func runFieldMetaCheck[T any](_ context.Context, _ *Manager[T], pipeline *pipelineState[T]) error {
	if pipeline.target == nil {
		return nil
	}
	violations := typeinfo.CheckFieldMeta(pipeline.target)
	if len(violations) == 0 {
		return nil
	}
	errs := make([]error, 0, len(violations))
	for _, v := range violations {
		if err := pipeline.finding("fastconf:field-meta", fmt.Errorf("%w: %s", fcerr.ErrInvalid, v.Msg)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// --- validate ---

func runValidate[T any](_ context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	for i, validate := range m.opts.Validators {
		name := ""
		if pipeline.dryRun {
			name = fmt.Sprintf("validator[%d]", i)
		}
		if err := pipeline.finding(name, validate(pipeline.target)); err != nil {
			return fmt.Errorf("%w: %w", fcerr.ErrInvalid, err)
		}
	}
	return nil
}

// --- policy ---

func runPolicy[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	if len(m.opts.Policies) == 0 {
		return nil
	}
	polErr, warns := m.evaluatePolicies(ctx, pipeline.target, pipeline.reason)
	if pipeline.dryRun {
		// Plan mode: do not block the swap (there is no swap), but capture all
		// findings so the caller can surface them in PlanResult.Policies.
		pipeline.policyViolations = append(pipeline.policyViolations, warns...)
		if polErr != nil {
			pipeline.policyViolations = append(pipeline.policyViolations, polErr.Violations...)
		}
		return nil
	}
	for _, w := range warns {
		m.opts.Logger.LogAttrs(ctx, slog.LevelWarn, "fastconf policy warning", slog.String("rule", w.Rule), slog.String("path", w.Path), slog.String("msg", w.Message))
	}
	if polErr != nil {
		return polErr
	}
	return nil
}

func (m *Manager[T]) evaluatePolicies(ctx context.Context, cfg *T, reason string) (*PolicyError, []policy.Violation) {
	if len(m.opts.Policies) == 0 {
		return nil, nil
	}
	var errs []policy.Violation
	var warns []policy.Violation
	for _, p := range m.opts.Policies {
		vs, err := p.EvaluateAny(ctx, cfg, reason, m.tenant)
		if err != nil {
			errs = append(errs, policy.Violation{
				Rule:     p.Name(),
				Message:  "evaluation error: " + err.Error(),
				Severity: policy.SeverityError,
			})
			continue
		}
		for _, v := range vs {
			if v.Rule == "" {
				v.Rule = p.Name()
			}
			if v.Severity == policy.SeverityError {
				errs = append(errs, v)
			} else {
				warns = append(warns, v)
			}
		}
	}
	if len(errs) == 0 {
		return nil, warns
	}
	return &PolicyError{Violations: errs}, warns
}

// anyPolicy is the type-erased policy contract used by WithPolicy.
type anyPolicy interface {
	Name() string
	EvaluateAny(ctx context.Context, cfg any, reason, tenant string) ([]policy.Violation, error)
}

// adaptPolicy erases a policy type, reporting a violation if evaluation receives the wrong type.
func adaptPolicy[T any](p policy.Policy[T]) anyPolicy {
	return policyAdapter[T]{p: p}
}

type policyAdapter[T any] struct{ p policy.Policy[T] }

func (a policyAdapter[T]) Name() string { return a.p.Name() }

func (a policyAdapter[T]) EvaluateAny(ctx context.Context, cfg any, reason, tenant string) ([]policy.Violation, error) {
	c, ok := cfg.(*T)
	if !ok {
		return []policy.Violation{{
			Path:     "",
			Message:  "policy: type mismatch (framework bug)",
			Severity: policy.SeverityError,
			Rule:     a.p.Name(),
		}}, nil
	}
	return a.p.Evaluate(ctx, policy.Input[T]{Config: c, Reason: reason, Tenant: tenant})
}
