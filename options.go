package fastconf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/coalesce"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/obs"
	"github.com/fastabc/fastconf/internal/provenance"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/internal/secret"
	"github.com/fastabc/fastconf/policy"
)

// Option configures a Manager. options apply in order; later options
// override earlier ones for single-valued settings. nil values are ignored.
type Option func(*options)

// Axis adds WithDir/<Dir>/<value> above profile overlays and below generators.
// A present Env variable supplies its value; an empty value disables the axis.
// When absent, FromHostname uses os.Hostname. Higher Priority wins; declaration
// order breaks ties. See docs/cookbook/sources/layers.md.
type Axis struct {
	Dir          string
	Env          string
	Priority     int
	FromHostname bool
}

// WithDecodeFormat selects the struct bridge and typed-value hashing format:
// JSON (default, json tags) or YAML (yaml tags). Source formats are independent;
// JSON numbers remain numeric in the YAML bridge. Custom marshalers must include
// all relevant fields deterministically. Diagnostic views still use JSON names and
// omit json:"-"; fc metadata applies with either bridge. Other formats fail construction.
// See docs/design/spec.md#decoding.
func WithDecodeFormat(f Format) Option {
	return func(o *options) {
		switch f {
		case JSON:
			o.yamlBridge = false
		case YAML:
			o.yamlBridge = true
		default:
			o.optionErrs = append(o.optionErrs,
				fmt.Errorf("%w: WithDecodeFormat(%s): want JSON or YAML", fcerr.ErrFastConf, f))
		}
	}
}

// UnknownFields selects what happens when the merged configuration has a
// key that no field of *T decodes (typically a misspelling).
type UnknownFields uint8

const (
	// UnknownWarn (the default) logs the decoder's unknown-field warning and
	// keeps decoding. Repeated identical warnings are suppressed. Configure
	// WithLogger to receive warnings; the default logger discards output.
	UnknownWarn UnknownFields = iota
	// UnknownError fails the reload with ErrDecode naming the key.
	UnknownError
	// UnknownIgnore silently drops unknown keys.
	UnknownIgnore
)

// WithUnknownFields sets the unknown-key policy; see [UnknownFields]. It
// only applies to struct targets; map-typed configurations accept any key.
// Values outside the UnknownFields constants fail construction.
func WithUnknownFields(mode UnknownFields) Option {
	return func(o *options) {
		switch mode {
		case UnknownWarn, UnknownError, UnknownIgnore:
			o.unknownFields = mode
		default:
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithUnknownFields: invalid mode %d", fcerr.ErrFastConf, mode))
		}
	}
}

// DefaultDir is the configuration root directory used when WithDir is
// not supplied. It follows the conf.d convention from /etc/conf.d.
const DefaultDir = "conf.d"

// WithDir sets the configuration root directory.
func WithDir(dir string) Option { return func(o *options) { o.dir = dir } }

// WithoutDirDiscovery skips the conventional config directory, its metadata and
// its implicit watch roots. Explicit providers, generators, watch paths and
// WithMergeKeys still apply. A load without any input returns ErrNoSources.
func WithoutDirDiscovery() Option { return func(o *options) { o.skipDiscovery = true } }

// WithFS uses f instead of the OS filesystem; file watching is disabled.
func WithFS(f fs.FS) Option { return func(o *options) { o.fsys = f } }

// WithStrictMerge enables strict merging: rejects unknown file extensions,
// special files, a missing base directory and raw merge type conflicts.
// WithUnknownFields governs struct keys. A true spec.strict in root metadata
// also enables strictness.
func WithStrictMerge() Option { return func(o *options) { o.strict = true } }

// WithLogger replaces the default silent logger, including UnknownWarn output.
// A nil logger fails construction. Panics from the supplied telemetry sink
// do not affect configuration operations.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l == nil {
			o.optionErrs = append(o.optionErrs,
				fmt.Errorf("%w: WithLogger(nil)", fcerr.ErrFastConf))
			return
		}
		o.logger = obs.GuardLogger(l)
	}
}

// Watch configures directory coalescing: Quiet after the last event or MaxLag
// since the first, shortened by SwapHint for Kubernetes swaps. ProfileK8s is the
// default preset; non-zero timing fields override it. WithWatch enables file
// watching for directory layers and provider WatchPaths; native Watch runs independently.
type Watch struct {
	Paths    []string
	Quiet    time.Duration
	MaxLag   time.Duration
	SwapHint time.Duration
	Profile  CoalesceProfile
}

// WithWatch enables the file watcher; see [Watch]. Repeated calls accumulate
// Paths and incrementally override positive timing windows without resetting
// earlier timings unless Profile is explicitly specified. Negative timing
// values fail construction.
func WithWatch(w Watch) Option {
	return func(o *options) {
		o.fileWatch = true
		o.watchPaths = append(o.watchPaths, w.Paths...)
		if w.Profile != coalesce.ProfileUnspecified {
			o.coalesceWindows = w.Profile.Apply()
		}
		if w.Quiet < 0 || w.MaxLag < 0 || w.SwapHint < 0 {
			o.optionErrs = append(o.optionErrs,
				fmt.Errorf("%w: WithWatch: timing windows must not be negative", fcerr.ErrFastConf))
			return
		}
		if w.Quiet > 0 {
			o.coalesceWindows.Quiet = w.Quiet
		}
		if w.MaxLag > 0 {
			o.coalesceWindows.MaxLag = w.MaxLag
		}
		if w.SwapHint > 0 {
			o.coalesceWindows.SwapHint = w.SwapHint
		}
	}
}

// Default coalescer windows for the file-system watcher. Events on a
// single watched parent directory are collapsed into a single reload
// using these timings. See the internal/coalesce package; runtime
// overrides go through WithWatch(Watch{...}).
const (
	DefaultCoalesceQuiet    = coalesce.DefaultQuiet
	DefaultCoalesceMaxLag   = coalesce.DefaultMaxLag
	DefaultCoalesceSwapHint = coalesce.DefaultSwapHint
)

// CoalesceProfile is the public re-export of the coalescer preset
// selector. Use ProfileK8s in production and ProfileLocalDev when
// iterating against editors that write via unlink-rename cascades.
type CoalesceProfile = coalesce.Profile

// CoalesceProfile values mirroring the internal/coalesce constants.
const (
	ProfileUnspecified = coalesce.ProfileUnspecified
	ProfileK8s         = coalesce.ProfileK8s
	ProfileLocalDev    = coalesce.ProfileLocalDev
)

// WithAxes adds extra overlay axes; see [Axis]. Repeated calls accumulate.
func WithAxes(axes ...Axis) Option {
	return func(o *options) {
		if len(o.axes)+len(axes) > scan.MaxAxes {
			o.optionErrs = append(o.optionErrs,
				fmt.Errorf("%w: WithAxes: at most %d axes fit in the file priority band", fcerr.ErrFastConf, scan.MaxAxes))
			return
		}
		for _, a := range axes {
			o.axes = append(o.axes, scan.AxisSpec(a))
		}
	}
}

// WithTenant tags the manager with a tenant id. The id is stamped on every
// ReloadCause and passed to policies as policy.Input.Tenant. Keep your own
// map of per-tenant managers; each is an ordinary New call with its own
// WithTenant.
func WithTenant(id string) Option {
	return func(o *options) { o.tenant = id }
}

// SecretRedactor converts secret values into display values.
type SecretRedactor = secret.Redactor

// SecretRef identifies an opaque secret reference.
type SecretRef = secret.Ref

// SecretResolver recognizes and resolves secret references.
type SecretResolver = secret.Resolver

// SecretResolverFunc adapts functions to SecretResolver.
type SecretResolverFunc = secret.ResolverFunc

// WithRedactor sets how redacted views display a secret value (default
// "***REDACTED***"). Which values are secret is
// decided by fc:"secret" tags and WithSecretPaths.
func WithRedactor(r SecretRedactor) Option {
	return func(o *options) { o.secretRedactor = r }
}

// WithSecretPaths accumulates dotted secret patterns for every diagnostic view,
// including map targets. * matches one segment, ** any number; lists use indices.
// Literal dots cannot be escaped: mask their parent or use wildcards. Explain
// conservatively masks ambiguous dotted paths, potentially hiding nested keys.
func WithSecretPaths(patterns ...string) Option {
	return func(o *options) { o.secretPaths = append(o.secretPaths, patterns...) }
}

// WithProvenance sets the amount of source attribution retained in snapshots.
// Values outside the ProvenanceLevel constants fail construction.
func WithProvenance(level ProvenanceLevel) Option {
	return func(o *options) {
		switch level {
		case ProvenanceOff, ProvenanceTopLevel, ProvenanceFull:
			o.provenance = level
		default:
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithProvenance: invalid level %d", fcerr.ErrFastConf, level))
		}
	}
}

// WithHistory retains up to n committed snapshots; zero disables history.
// A negative capacity makes New return an error.
func WithHistory(n int) Option {
	return func(o *options) {
		if n < 0 {
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithHistory: capacity must be non-negative", fcerr.ErrFastConf))
			return
		}
		o.historyCap = n
	}
}

// WithProvider registers providers. Merge order follows each provider's
// Describe().Priority (higher wins); equal priorities merge in declaration
// order, across calls as well as within one. nil entries fail construction.
func WithProvider(ps ...contracts.Provider) Option {
	return func(o *options) {
		for i, p := range ps {
			if p == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithProvider: nil provider at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.addProvider(p)
		}
	}
}

// WithGenerator registers generators; nil entries fail construction.
func WithGenerator(gs ...contracts.Generator) Option {
	return func(o *options) {
		for i, g := range gs {
			if g == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithGenerator: nil generator at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.generators = append(o.generators, g)
		}
	}
}

// WithTypedHook adds typed decode hooks (string → time.Duration, net.IP,
// ...) that run on top of the defaults; nil entries fail construction.
func WithTypedHook(hs ...codec.TypedHook) Option {
	return func(o *options) {
		for i, h := range hs {
			if h == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithTypedHook: nil hook at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.typedHooks = append(o.typedHooks, h)
		}
	}
}

// WithoutDefaultTypedHooks disables the built-in typed decode hooks.
func WithoutDefaultTypedHooks() Option {
	return func(o *options) { o.disableDefaultHooks = true }
}

// WithMergeKeys sets the identity field for keyed-slice merging at each dotted path.
func WithMergeKeys(keys map[string]string) Option {
	return func(o *options) { o.addMergeKeys(keys) }
}

// WithTransform appends functions that rewrite the merged tree after merge
// and before decoding into *T (rename keys, inject computed values,
// migrate schema versions). They run in declaration order, across calls,
// on the reload goroutine; an error aborts the reload. nil entries fail
// construction.
func WithTransform(fns ...func(map[string]any) error) Option {
	return func(o *options) {
		for i, fn := range fns {
			if fn == nil {
				o.optionErrs = append(o.optionErrs,
					fmt.Errorf("%w: WithTransform: nil function at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.transforms = append(o.transforms, fn)
		}
	}
}

// WithValidator appends validators that run after decoding and defaults. The
// first failing validator aborts the reload (Plan runs them all and reports
// each). nil entries fail construction.
func WithValidator[T any](fns ...func(*T) error) Option {
	return func(o *options) {
		for i, v := range fns {
			if v == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithValidator: nil validator at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.targetTypes = append(o.targetTypes, typedOptionCheck{option: "WithValidator", index: i, typ: reflect.TypeFor[T]()})
			o.validators = append(o.validators, func(target any) error {
				t, ok := target.(*T)
				if !ok {
					return fcerr.ErrInvalid
				}
				return v(t)
			})
		}
	}
}

// ApplyInfo describes a candidate at activation time. Generation is the
// generation on success, unchanged for a reload that would not publish.
// Revisions is a private copy of the candidate's unambiguous provider revisions.
type ApplyInfo struct {
	Trigger    ReloadTrigger
	Reason     string
	Generation uint64
	Revisions  map[string]string
}

// WithApplier registers a synchronous activation step before New publishes its
// initial state (prev is nil), before value-changing reloads and before rollback.
// Plan, Load and LoadFile never activate. Treat both values as read-only.
//
// A manager has at most one activation owner: registering WithApplier twice
// fails construction before either callback runs. Use validators for pure checks.
// An error or panic aborts publication with ErrApply and the underlying error
// or ErrPanic. FastConf cannot undo external effects. Coordinate resources in
// the host and return nil once activated, even if cancellation races with success.
// Honor ctx during preparation.
// Do not call back into the manager or Push.Apply on the writer.
func WithApplier[T any](fn func(ctx context.Context, prev, next *T, meta ApplyInfo) error) Option {
	return func(o *options) {
		if fn == nil {
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithApplier(nil)", fcerr.ErrFastConf))
			return
		}
		if o.applier != nil {
			o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithApplier: only one activation owner is allowed", fcerr.ErrFastConf))
			return
		}
		o.targetTypes = append(o.targetTypes, typedOptionCheck{option: "WithApplier", typ: reflect.TypeFor[T]()})
		o.applier = func(ctx context.Context, prev, next any, meta ApplyInfo) error {
			// checkTypedOptions verifies T before use. Initial prev is a typed nil.
			return fn(ctx, prev.(*T), next.(*T), meta)
		}
	}
}

// WithApplyOnEqual runs the registered applier even on equal-value reloads.
// It does not force publication, history entries or subscriber notifications.
func WithApplyOnEqual() Option {
	return func(o *options) { o.applyOnEqual = true }
}

// DefaultProfileEnv is the environment variable FastConf reads when
// neither Profile.Names nor Profile.Env is set.
const DefaultProfileEnv = "APP_PROFILE"

// Profile selects overlays using Names, then comma-separated Env (default APP_PROFILE),
// then Default, then root spec.defaultProfile. Each directory's match expression
// (or its name when absent) must match the active set; Match adds a global filter.
// See docs/cookbook/sources/layers.md for metadata and selection examples.
type Profile struct {
	Names   []string
	Env     string
	Default string
	Match   string
}

// WithProfile installs the profile selection. A zero value uses the
// environment and root _meta.yaml defaults described by Profile; base
// alone is loaded when none selects a profile.
func WithProfile(p Profile) Option {
	return func(o *options) {
		o.baseOnly = false
		o.profileNames = trimProfiles(nil, p.Names)
		o.profileEnv = p.Env
		o.profileDefault = p.Default
		o.profileMatch = p.Match
	}
}

// WithBaseOnly disables overlay profile selection, ignoring APP_PROFILE and
// _meta.yaml spec.defaultProfile so only base layers (plus axes/providers) load.
func WithBaseOnly() Option {
	return func(o *options) { o.baseOnly = true }
}

// WithPolicy appends policies evaluated before committing a configuration.
// nil entries fail construction.
func WithPolicy[T any](ps ...policy.Policy[T]) Option {
	return func(o *options) {
		for i, p := range ps {
			if p == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithPolicy: nil policy at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.targetTypes = append(o.targetTypes, typedOptionCheck{option: "WithPolicy", index: i, typ: reflect.TypeFor[T]()})
			o.policies = append(o.policies, adaptPolicy(p))
		}
	}
}

// WithSecretResolver appends secret resolvers evaluated before decoding.
// The first recognizer for each leaf resolves it; nil entries fail construction.
func WithSecretResolver(rs ...SecretResolver) Option {
	return func(o *options) {
		for i, r := range rs {
			if r == nil {
				o.optionErrs = append(o.optionErrs, fmt.Errorf("%w: WithSecretResolver: nil resolver at #%d", fcerr.ErrFastConf, i))
				continue
			}
			o.secretResolvers = append(o.secretResolvers, r)
		}
	}
}

// PrefixSecretResolver adapts a prefix and application-owned decrypter.
// Empty scheme/prefix or a nil resolve function returns an error.
func PrefixSecretResolver(scheme, prefix string, resolve func(context.Context, string) (string, error)) (SecretResolver, error) {
	if scheme == "" || prefix == "" || resolve == nil {
		return nil, fmt.Errorf("%w: PrefixSecretResolver: scheme, prefix and resolve function are required", fcerr.ErrFastConf)
	}
	return SecretResolverFunc{
		RecognizeFn: func(v string) (SecretRef, bool) {
			body, ok := strings.CutPrefix(v, prefix)
			return SecretRef{Scheme: scheme, Body: body}, ok
		},
		ResolveFn: func(ctx context.Context, ref SecretRef) (string, error) { return resolve(ctx, ref.Body) },
	}, nil
}

type options struct {
	dir  string
	fsys fs.FS
	// LoadFile and WithoutDirDiscovery bypass directory metadata and profiles.
	skipDiscovery bool
	// ProfileNames, when non-empty, is the active profile set; otherwise
	// the set comes from $ProfileEnv (comma-separated), then ProfileDefault.
	baseOnly       bool
	profileNames   []string
	profileMatch   string
	profileEnv     string
	profileDefault string
	strict         bool // strict discovery and raw merge; unknownFields controls typed decoding
	logger         *slog.Logger
	providers      []providerEntry
	notifiers      []contracts.Notifier
	resyncInterval time.Duration

	fileWatch       bool
	coalesceWindows coalesce.Options
	watchPaths      []string
	axes            []scan.AxisSpec

	targetTypes    []typedOptionCheck
	validators     []func(any) error
	applier        func(context.Context, any, any, ApplyInfo) error
	applyOnEqual   bool
	transforms     []func(map[string]any) error
	provenance     provenance.Level
	historyCap     int
	secretRedactor secret.Redactor
	secretPaths    []string
	// yamlBridge decodes *T through yaml instead of the default json bridge.
	yamlBridge      bool
	unknownFields   UnknownFields
	tracer          obs.Tracer
	policies        []anyPolicy
	optionErrs      []error
	secretResolvers []secret.Resolver

	generators []contracts.Generator

	typedHooks          []codec.TypedHook
	disableDefaultHooks bool

	mergeKeys map[string]string

	observers       []Observer
	observerTimeout time.Duration

	tenant string
}

// providerEntry is a registered provider plus the metadata read once from
// its Describe method. Registration-time overrides (ordered priorities)
// edit Info instead of wrapping the provider.
type providerEntry struct {
	provider contracts.Provider
	info     contracts.ProviderInfo
}

// addProvider registers p with its self-described metadata.
func (o *options) addProvider(p contracts.Provider) {
	o.providers = append(o.providers, providerEntry{provider: p, info: contracts.Describe(p)})
}

func defaultOptions() options {
	base := slog.New(slog.NewJSONHandler(io.Discard, nil))
	return options{
		dir:             DefaultDir,
		strict:          false,
		logger:          base,
		coalesceWindows: coalesce.ProfileK8s.Apply(),
		tracer:          obs.NoopTracer{},
		observerTimeout: DefaultObserverTimeout,
	}
}

func resolveOptions(opts []Option) (options, error) {
	o := defaultOptions()
	for _, fn := range opts {
		if fn == nil {
			continue
		}
		fn(&o)
	}
	if o.observerTimeout == 0 {
		o.observerTimeout = DefaultObserverTimeout
	}
	if len(o.optionErrs) > 0 {
		// Return every deferred error from Option closures (e.g. a nil
		// logger) before allocating any state. They are not logged: the
		// caller handles the returned error.
		return o, errors.Join(o.optionErrs...)
	}
	// Validate user-supplied profile expression at startup so syntax
	// errors fail loudly instead of silently matching nothing per overlay.
	if o.profileMatch != "" {
		if _, err := scan.Compile(o.profileMatch); err != nil {
			return o, fmt.Errorf("%w: WithProfile.Match: %v", fcerr.ErrFastConf, err)
		}
	}
	return o, nil
}

type typedOptionCheck struct {
	option string
	index  int
	typ    reflect.Type
}

func checkTypedOptions[T any](o *options) error {
	want := reflect.TypeFor[T]()
	for _, got := range o.targetTypes {
		if got.typ != want {
			return fmt.Errorf("%w: %s[#%d] registered for *%v, manager decodes *%v", fcerr.ErrFastConf, got.option, got.index, got.typ, want)
		}
	}
	return nil
}

func buildTypedHookPlan[T any](o *options) *codec.TypedHookPlan {
	// User hooks registered via WithTypedHook have highest precedence so they
	// can override built-in conversions (such as time.Duration or primitives).
	hooks := make([]codec.TypedHook, 0, len(o.typedHooks)+4)
	hooks = append(hooks, o.typedHooks...)
	if !o.disableDefaultHooks {
		hooks = append(hooks, codec.DefaultTypedHooks()...)
	}
	if len(hooks) == 0 {
		return nil
	}
	// Field selection must match the bridge that decodes the rewritten map.
	var planOpts []codec.PlanOption
	if !o.disableDefaultHooks {
		planOpts = append(planOpts, codec.WithListCoercion())
	}
	if o.yamlBridge {
		planOpts = append(planOpts, codec.WithYAMLFields())
	}
	return codec.BuildTypedHookPlan(reflect.TypeFor[T](), hooks, planOpts...)
}

// activeProfiles resolves the profile set: explicit names, then the
// comma-separated value of the profile env var (option, _meta.yaml, then
// DefaultProfileEnv), then the option default, then _meta.yaml's default.
func (o *options) activeProfiles(metaProfileEnv, metaDefault string) []string {
	if o.baseOnly {
		return nil
	}
	if len(o.profileNames) > 0 {
		return o.profileNames
	}
	env := o.profileEnv
	if env == "" {
		env = metaProfileEnv
	}
	if env == "" {
		env = DefaultProfileEnv
	}
	if v := trimProfiles(nil, strings.Split(os.Getenv(env), ",")); len(v) > 0 {
		return v
	}
	if o.profileDefault != "" {
		return []string{o.profileDefault}
	}
	if metaDefault != "" {
		return []string{metaDefault}
	}
	return nil
}

func (o *options) addMergeKeys(keys map[string]string) {
	if o.mergeKeys == nil {
		o.mergeKeys = map[string]string{}
	}
	maps.Copy(o.mergeKeys, keys)
}

func trimProfiles(dst []string, vals []string) []string {
	for _, x := range vals {
		x = strings.TrimSpace(x)
		if x != "" {
			dst = append(dst, x)
		}
	}
	return dst
}
