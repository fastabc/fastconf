package fastconf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/provenance"
	"github.com/fastabc/fastconf/internal/secret"
	"github.com/fastabc/fastconf/internal/typeinfo"
	"github.com/fastabc/fastconf/policy"
	"go.yaml.in/yaml/v3"
)

// pipelineState holds assembly inputs and incremental stage outputs.
// Only commit may publish them; Plan leaves manager state and history unchanged.
type pipelineState[T any] struct {
	trigger         ReloadTrigger
	reason          string
	staged          []stagedLayer
	sources         []SourceRef
	merged          map[string]any
	origins         *provenance.Index
	target          *T
	strict          bool
	appendSlices    bool
	mergeKeys       map[string]string
	resolvedSecrets [][]string

	// dryRun collects validation and policy findings instead of rejecting
	// the pipeline. Publication is handled separately by commit.
	dryRun bool

	// validatorReports is populated when dryRun is true.
	validatorReports []ValidatorReport

	// policyViolations collects policy findings in dryRun mode.
	// In normal reload, violations that reach SeverityError abort the pipeline
	// via a *PolicyError; here they are captured and returned in PlanResult.
	policyViolations []policy.Violation
}

// stage is one step in the reload pipeline.
type stage[T any] struct {
	name string
	run  func(context.Context, *Manager[T], *pipelineState[T]) error
}

// defaultStages defines the ordered reload pipeline shared by Reload and Plan.
// Assembly and commit remain outside it; see docs/design/spec.md#reload-pipeline.
func defaultStages[T any]() []stage[T] {
	return []stage[T]{
		{"merge", runMerge[T]},
		{"transform", runTransform[T]},
		{"secret", runSecretResolve[T]},
		{"defaults", runTagDefaults[T]},
		{"typed-hooks", runTypedHooks[T]},
		{"decode", runDecode[T]},
		{"field-meta", runFieldMetaCheck[T]},
		{"validate", runValidate[T]},
		{"policy", runPolicy[T]},
	}
}

// runStages executes every stage in order, recording metrics and
// spans per stage. Returns the first error encountered; subsequent
// stages are skipped.
func (m *Manager[T]) runStages(ctx context.Context, pipeline *pipelineState[T]) error {
	for i, s := range m.stages {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := s.name
		elapsed, err := m.runTimedStage(ctx, pipeline.trigger, "fastconf."+name, func(ctx context.Context, sp Span) error {
			err := s.run(ctx, m, pipeline)
			sp.SetAttribute("fastconf.stage", name)
			sp.SetAttribute("fastconf.stage.index", int64(i))
			sp.SetAttribute("fastconf.reload.reason", pipeline.reason)
			return err
		})
		if err != nil {
			m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "stage error", slog.String("stage", name), slog.Duration("elapsed", elapsed), slog.Any("err", err))
			return err
		}
		m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "stage done", slog.String("stage", name), slog.Duration("elapsed", elapsed))
	}
	return ctx.Err()
}

// runPipeline executes the shared commit/preview stages and hashes their result.
func (m *Manager[T]) runPipeline(ctx context.Context, a assemblyResult, trigger ReloadTrigger, reason string, dryRun bool) (*pipelineState[T], [32]byte, error) {
	p := &pipelineState[T]{trigger: trigger, reason: reason, staged: a.staged, strict: a.strict, appendSlices: a.appendSlices, mergeKeys: a.mergeKeys, dryRun: dryRun}
	if err := m.runStages(ctx, p); err != nil {
		return nil, [32]byte{}, err
	}
	hash, err := canonicalHash(p.target, m.opts.yamlBridge)
	if err != nil {
		return nil, hash, fmt.Errorf("%w: hash: %w", fcerr.ErrDecode, err)
	}
	return p, hash, nil
}

// finding retains successful validator reports in previews as well as failures.
func (p *pipelineState[T]) finding(name string, err error) error {
	if p.dryRun {
		p.validatorReports = append(p.validatorReports, ValidatorReport{Name: name, Err: err})
		return nil
	}
	return err
}

// --- merge ---

func runMerge[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {
	pipeline.merged = map[string]any{}
	pipeline.sources = make([]SourceRef, 0, len(pipeline.staged))
	pipeline.origins = provenance.NewIndex(m.opts.provenance)
	mergeOpt := confmap.Options{Strict: pipeline.strict, AppendSlices: pipeline.appendSlices, MergeKeys: pipeline.mergeKeys}
	for i, l := range pipeline.staged {
		if l.src.Kind == LayerPatch && l.bytes != nil {
			next, err := confmap.ApplyPatchInPlace(pipeline.merged, l.bytes)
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
					m.opts.logger.LogAttrs(ctx, slog.LevelDebug, "fastconf patch provenance skipped",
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
	for i, fn := range m.opts.transforms {
		if err := fn(pipeline.merged); err != nil {
			return fmt.Errorf("%w: transform[%d]: %w", fcerr.ErrTransform, i, err)
		}
	}
	return nil
}

// --- secret ---

func runSecretResolve[T any](ctx context.Context, m *Manager[T], pipeline *pipelineState[T]) error {

	if len(m.opts.secretResolvers) == 0 {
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
		for i, r := range m.opts.secretResolvers {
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
			if m.opts.provenance == provenance.Full {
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
	mode := m.opts.unknownFields
	input, err := encodeBridgeInput(pipeline.merged, m.opts.yamlBridge)
	if err != nil {
		return fmt.Errorf("%w: %w", fcerr.ErrDecode, err)
	}
	defer input.release()
	err = input.decode(pipeline.target, mode != UnknownIgnore)
	if mode == UnknownWarn && isUnknownField(err) {
		if !pipeline.dryRun {
			m.warnUnknownField(ctx, err)
		}
		pipeline.target = new(T)
		err = input.decode(pipeline.target, false)
	} else if err == nil && !pipeline.dryRun {
		m.lastUnknownField.Store("")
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
	for i, validate := range m.opts.validators {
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
	if len(m.opts.policies) == 0 {
		return nil
	}
	polErr, warns, ctxErr := m.evaluatePolicies(ctx, pipeline.target, pipeline.reason)
	if ctxErr != nil {
		return ctxErr
	}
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
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf policy warning", slog.String("rule", w.Rule), slog.String("path", w.Path), slog.String("msg", w.Message))
	}
	if polErr != nil {
		return polErr
	}
	return nil
}

func (m *Manager[T]) evaluatePolicies(ctx context.Context, cfg *T, reason string) (*PolicyError, []policy.Violation, error) {
	if len(m.opts.policies) == 0 {
		return nil, nil, nil
	}
	var errs []policy.Violation
	var warns []policy.Violation
	var evalCauses []error
	for _, p := range m.opts.policies {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		vs, err := p.EvaluateAny(ctx, cfg, reason, m.tenant)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, nil, err
			}
			evalCauses = append(evalCauses, err)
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
		return nil, warns, nil
	}
	return &PolicyError{Violations: errs, causes: evalCauses}, warns, nil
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

// jsonBufPool reuses bridge buffers up to 64 KiB; larger buffers are left to GC
// so a large reload does not pin peak memory.
var jsonBufPool = sync.Pool{
	New: func() any {
		buf := bytes.NewBuffer(make([]byte, 0, 4096))
		return buf
	},
}

const jsonBufRetainMax = 64 * 1024

// bridgeInput owns the bridge bytes for one pipeline decode, including a
// possible strict-to-loose retry. JSON buffers return to the bounded pool.
type bridgeInput struct {
	data   []byte
	buffer *bytes.Buffer
	yaml   bool
}

func encodeBridgeInput(m map[string]any, yamlBridge bool) (bridgeInput, error) {
	if yamlBridge {
		node, err := sortedYAMLNode(m)
		if err != nil {
			return bridgeInput{}, err
		}
		data, err := yaml.Marshal(node)
		return bridgeInput{data: data, yaml: true}, err
	}
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	input := bridgeInput{buffer: buf}
	if err := json.NewEncoder(buf).Encode(m); err != nil {
		input.release()
		return bridgeInput{}, err
	}
	input.data = buf.Bytes()
	return input, nil
}

func (e bridgeInput) release() {
	if e.buffer != nil && e.buffer.Cap() <= jsonBufRetainMax {
		jsonBufPool.Put(e.buffer)
	}
}

func (e bridgeInput) decode(target any, strict bool) error {
	if e.yaml {
		dec := yaml.NewDecoder(bytes.NewReader(e.data))
		dec.KnownFields(strict)
		if err := dec.Decode(target); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(e.data))
	dec.UseNumber()
	if strict {
		dec.DisallowUnknownFields()
	}
	return dec.Decode(target)
}

// isUnknownField reports whether err is a strict decode's unknown-key error.
func isUnknownField(err error) bool {
	if err == nil {
		return false
	}
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return true
	}
	var te *yaml.TypeError
	if errors.As(err, &te) {
		for _, msg := range te.Errors {
			if strings.Contains(msg, "not found in type") {
				return true
			}
		}
	}
	return false
}

// warnIfYAMLOnlyTags checks top-level exported fields once per construction,
// warning when the default JSON bridge would ignore YAML-only tags.
func warnIfYAMLOnlyTags[T any](ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		return
	}
	t := reflect.TypeFor[T]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	var (
		hasYAML bool
		hasJSON bool
	)
	typeinfo.StructFields(t, 0, func(f reflect.StructField, _ []int) {
		hasJSON = hasJSON || f.Tag.Get("json") != ""
		hasYAML = hasYAML || f.Tag.Get("yaml") != ""
	})
	if hasJSON || !hasYAML {
		return
	}
	logger.LogAttrs(ctx, slog.LevelWarn, "fastconf: T has yaml tags but no json tags; the default JSON decoder ignores yaml tags. "+
		"Add WithDecodeFormat(YAML) or json struct tags.", slog.String("type", t.String()))
}

// warnUnknownField logs err unless it repeats the previously logged one.
func (m *Manager[T]) warnUnknownField(ctx context.Context, err error) {
	msg := err.Error()
	if prev, _ := m.lastUnknownField.Load().(string); prev == msg {
		return
	}
	m.lastUnknownField.Store(msg)
	m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf: configuration key has no matching field; ignored (WithUnknownFields(UnknownError) rejects it)", slog.String("err", msg))
}

// Defaulter supplies computed defaults after decoding, which already includes
// absent-key default tags, and before validation. It is called once per pipeline
// execution when *T implements it; use it to replace zero values.
type Defaulter interface {
	Defaults()
}
