package fastconf

import (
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
)

type options struct {
	dir  string
	fsys fs.FS
	// LoadFile bypasses directory metadata, profiles and layer discovery.
	skipDiscovery bool
	// ProfileNames, when non-empty, is the active profile set; otherwise
	// the set comes from $ProfileEnv (comma-separated), then ProfileDefault.
	baseOnly       bool
	profileNames   []string
	profileMatch   string
	profileEnv     string
	profileDefault string
	strict         bool
	logger         *slog.Logger
	providers      []providerEntry
	notifiers      []contracts.Notifier
	resyncInterval time.Duration

	fileWatch       bool
	coalesceWindows coalesce.Options
	watchPaths      []string
	axes            []scan.AxisSpec

	targetTypes    []reflect.Type
	validators     []func(any) error
	transforms     []func(map[string]any) error
	provenance     provenance.Level
	historyCap     int
	secretRedactor secret.Redactor
	secretPaths    []string
	// YAMLBridge decodes *T through yaml instead of the default json bridge.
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

func checkTypedOptions[T any](o *options) error {
	want := reflect.TypeFor[T]()
	for _, got := range o.targetTypes {
		if got != want {
			return fmt.Errorf("%w: WithValidator/WithPolicy registered for *%v, manager decodes *%v", fcerr.ErrFastConf, got, want)
		}
	}
	return nil
}

func buildTypedHookPlan[T any](o *options) *codec.TypedHookPlan {
	// Build the typed hook plan once. Defaults are included unless
	// WithoutDefaultTypedHooks was set.
	hooks := []codec.TypedHook{}
	if !o.disableDefaultHooks {
		hooks = append(hooks, codec.DefaultTypedHooks()...)
	}
	hooks = append(hooks, o.typedHooks...)
	if !o.disableDefaultHooks {
		hooks = append(hooks, codec.NamedPrimitiveHook{})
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
