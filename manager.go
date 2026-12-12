package fastconf

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/internal/secret"
	"github.com/fastabc/fastconf/internal/typeinfo"
	"github.com/fastabc/fastconf/internal/watcher"
	"github.com/fastabc/fastconf/providers/support"
)

// Manager publishes immutable typed snapshots with lock-free reads and one writer.
// Call Close or Shutdown to release workers. See ExampleNew for construction.
type Manager[T any] struct {
	state      atomic.Pointer[State[T]]
	opts       options
	stages     []stage[T]
	layerCache layerCache
	// metaKeys caches the combined _meta.yaml + WithMergeKeys table per
	// _meta.yaml content; owned by the single writer like layerCache.
	metaKeys metaKeysCache
	// acceptedInputFingerprint can advance without a new snapshot when only source
	// bytes change. Zero disables the shortcut. Owned by the single writer.
	acceptedInputFingerprint [32]byte
	snapshotGeneration       atomic.Uint64
	closeOnce                sync.Once
	closeDone                chan struct{}
	// lifetime is canceled exactly once, by Shutdown (or by a failed New /
	// finished Load); its Done channel is the only close signal.
	lifetimeCancel context.CancelFunc
	lifetime       context.Context

	// Subscriber callbacks are copied under the lock, then run without it.
	subscriberMu  sync.RWMutex
	subscribers   map[uint64]subscriber[T]
	subscriberSeq atomic.Uint64

	// Background goroutines spawned by startFileWatcher / startProviderWatchers.
	bgWG           sync.WaitGroup
	fileWatcher    *watcher.Watcher
	dirSlotsMu     sync.Mutex
	dirReloadSlots map[string]*dirReloadSlot // directory key → *dirReloadSlot
	// Serialized external reload trigger; watcher → reloadCh → reload goroutine.
	reloadCh chan reloadRequest
	// A single pending refresh survives provider notification overflow.
	overflowResyncCh chan struct{}

	// Writer-owned, evict-oldest error queue; closed after the reload loop exits.
	errorsCh chan fcerr.ReloadError

	// Optional in-memory history ring + watch-pause toggle.
	history      *ring[State[T]]
	historyMu    sync.Mutex
	eventsPaused atomic.Bool

	// Tenant tag used by policy evaluation and committed events.
	tenant string

	// Immutable hook metadata, nil when all hooks are disabled.
	typedHookPlan *codec.TypedHookPlan
	redactionPlan *secret.Plan
	tagDefaults   []typeinfo.TagDefault

	// lastUnknownField is the last unknown-key message logged under
	// UnknownWarn, so a persistent typo logs once rather than every reload.
	lastUnknownField atomic.Value
	// Custom encoders/decoders and Defaulter may consult external state on each reload.
	customEncoding bool
	hasDefaulter   bool
}

// New registers file watches before loading synchronously, then starts the writer.
// ctx bounds initialization only; background work retains its values until Close
// or Shutdown. A failed initial load releases its file watcher and starts no writer.
func New[T any](ctx context.Context, opts ...Option) (*Manager[T], error) {
	m, err := newManager[T](ctx, opts)
	if err != nil {
		return nil, err
	}
	if m.opts.fileWatch {
		if err := m.startFileWatcher(m.lifetime); err != nil {
			_ = m.Close()
			return nil, err
		}
	}
	if err := m.reload(ctx, TriggerInitial, "initial", ""); err != nil {
		_ = m.Close()
		return nil, err
	}
	m.startBackground()
	return m, nil
}

// Load resolves options and runs New's initial pipeline without starting workers.
// The returned State remains valid for read-only inspection without a Close call.
func Load[T any](ctx context.Context, opts ...Option) (*State[T], error) {
	m, err := newManager[T](ctx, opts)
	if err != nil {
		return nil, err
	}
	defer m.lifetimeCancel()
	return m.load(ctx)
}

func (m *Manager[T]) load(ctx context.Context) (*State[T], error) {
	if err := m.reload(ctx, TriggerInitial, "load", ""); err != nil {
		return nil, err
	}
	return m.Snapshot(), nil
}

type typeSpecKey struct {
	typ        reflect.Type
	yamlBridge bool
}

type compiledTypeSpec struct {
	foreignYAMLPath string
	foreignYAMLPkg  string
	foreignYAMLOK   bool
	fcTagErr        error
	tagDefaults     []typeinfo.TagDefault
	tagDefaultsErr  error
	defaultHookPlan *codec.TypedHookPlan
	customEncoding  bool
	hasDefaulter    bool

	defaultCheckOnce sync.Once
	defaultCheckErr  error
}

var compiledTypeCache sync.Map // map[typeSpecKey]*compiledTypeSpec

func getCompiledTypeSpec[T any](yamlBridge bool) *compiledTypeSpec {
	t := reflect.TypeFor[T]()
	key := typeSpecKey{typ: t, yamlBridge: yamlBridge}
	if v, ok := compiledTypeCache.Load(key); ok {
		return v.(*compiledTypeSpec)
	}
	spec := &compiledTypeSpec{
		fcTagErr:       typeinfo.ValidateFCTags(t),
		customEncoding: hasCustomEncoding(t),
		hasDefaulter:   reflect.TypeFor[*T]().Implements(reflect.TypeFor[Defaulter]()),
	}
	if yamlBridge {
		spec.foreignYAMLPath, spec.foreignYAMLPkg, spec.foreignYAMLOK = typeinfo.ForeignYAMLNodeHook(t)
	}
	spec.tagDefaults, spec.tagDefaultsErr = typeinfo.TagDefaultsFor(t, yamlBridge)
	var planOpts []codec.PlanOption
	planOpts = append(planOpts, codec.WithListCoercion())
	if yamlBridge {
		planOpts = append(planOpts, codec.WithYAMLFields())
	}
	spec.defaultHookPlan = codec.BuildTypedHookPlan(t, codec.DefaultTypedHooks(), planOpts...)
	actual, _ := compiledTypeCache.LoadOrStore(key, spec)
	return actual.(*compiledTypeSpec)
}

// prepareEvalEngine resolves options, validates struct metadata/defaults, and
// builds the typed hook plan shared by LoadFile, Load and Manager. Static type
// analysis is cached process-wide per (T, yamlBridge).
func prepareEvalEngine[T any](ctx context.Context, opts []Option) (o options, hookPlan *codec.TypedHookPlan, defs []typeinfo.TagDefault, spec *compiledTypeSpec, err error) {
	o, err = resolveOptions(opts)
	if err != nil {
		return o, nil, nil, nil, err
	}
	if err = checkTypedOptions[T](&o); err != nil {
		return o, nil, nil, nil, err
	}
	spec = getCompiledTypeSpec[T](o.yamlBridge)
	if !o.yamlBridge {
		warnIfYAMLOnlyTags[T](ctx, o.logger)
	} else if spec.foreignYAMLOK {
		return o, nil, nil, nil, fmt.Errorf("%w: WithDecodeFormat(YAML): field %q implements UnmarshalYAML(*yaml.Node) from %s; the bridge only calls hooks that import %s",
			fcerr.ErrFastConf, spec.foreignYAMLPath, spec.foreignYAMLPkg, typeinfo.BridgeYAMLPkg)
	}
	if spec.fcTagErr != nil {
		return o, nil, nil, nil, fmt.Errorf("%w: %w", fcerr.ErrFastConf, spec.fcTagErr)
	}
	if spec.tagDefaultsErr != nil {
		return o, nil, nil, nil, fmt.Errorf("%w: %w", fcerr.ErrFastConf, spec.tagDefaultsErr)
	}
	defs = spec.tagDefaults
	defer recoverPanic(ctx, o.logger, "default-tag", &err)

	useDefaultHooks := !o.disableDefaultHooks && len(o.typedHooks) == 0
	if useDefaultHooks {
		hookPlan = spec.defaultHookPlan
	} else {
		hookPlan = buildTypedHookPlan[T](&o)
	}
	if len(defs) > 0 {
		// Validation decodes into T and may run user-defined unmarshalers.
		// Cache only static validation: a panic completes sync.Once without
		// setting defaultCheckErr, and a dynamic decoder can change its result.
		if useDefaultHooks && !spec.customEncoding {
			spec.defaultCheckOnce.Do(func() {
				spec.defaultCheckErr = verifyTagDefaults[T](defs, hookPlan, o.yamlBridge)
			})
			if spec.defaultCheckErr != nil {
				return o, nil, nil, nil, spec.defaultCheckErr
			}
		} else if err = verifyTagDefaults[T](defs, hookPlan, o.yamlBridge); err != nil {
			return o, nil, nil, nil, err
		}
	}
	return o, hookPlan, defs, spec, nil
}

func verifyTagDefaults[T any](defs []typeinfo.TagDefault, hookPlan *codec.TypedHookPlan, yamlBridge bool) error {
	tree := map[string]any{}
	typeinfo.InjectTagDefaults(tree, defs, true, nil)
	if err := hookPlan.Apply(tree); err != nil {
		return fmt.Errorf("%w: default tag: %w", fcerr.ErrFastConf, err)
	}
	input, err := encodeBridgeInput(tree, yamlBridge)
	if err != nil {
		return fmt.Errorf("%w: default tag: %w", fcerr.ErrFastConf, err)
	}
	defer input.release()
	if err := input.decode(new(T), false); err != nil {
		return fmt.Errorf("%w: default tag: %w", fcerr.ErrFastConf, err)
	}
	return nil
}

// newManager resolves options and prepares shared state without loading sources
// or starting workers. New and Load differ only in their lifecycle ownership.
func newManager[T any](ctx context.Context, opts []Option) (*Manager[T], error) {
	o, hookPlan, defs, spec, err := prepareEvalEngine[T](ctx, opts)
	if err != nil {
		return nil, err
	}
	// ctx bounds initialisation only: background work keeps its values
	// (trace ids, loggers) but ends solely via Close/Shutdown.
	lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
	return &Manager[T]{
		opts:             o,
		lifetime:         lifetime,
		lifetimeCancel:   cancel,
		stages:           defaultStages[T](),
		closeDone:        make(chan struct{}),
		subscribers:      map[uint64]subscriber[T]{},
		dirReloadSlots:   map[string]*dirReloadSlot{},
		reloadCh:         make(chan reloadRequest, reloadChanCap),
		overflowResyncCh: make(chan struct{}, 1),
		errorsCh:         make(chan fcerr.ReloadError, errorsChanCap),
		history:          newRing[State[T]](o.historyCap),
		tenant:           o.tenant,
		typedHookPlan:    hookPlan,
		tagDefaults:      defs,
		redactionPlan:    secret.Compile(reflect.TypeFor[T](), o.secretPaths),
		customEncoding:   spec.customEncoding,
		hasDefaulter:     spec.hasDefaulter,
	}, nil
}

func (m *Manager[T]) startBackground() {
	m.bgWG.Add(1)
	go m.reloadLoop()
	// Provider Watch is its own opt-in (a nil channel means "no watch"),
	// so it does not depend on the file-watcher switch.
	m.startProviderWatchers(m.lifetime)
	m.startNotifiers(m.lifetime)
}

// Get returns a pointer to the current snapshot's value. Zero
// allocation, O(1), lock-free. The returned value MUST be treated as
// read-only.
func (m *Manager[T]) Get() *T {
	if m == nil {
		return nil
	}
	if s := m.state.Load(); s != nil {
		return s.Value()
	}
	return nil
}

// Snapshot returns the full immutable State[T] snapshot used for
// diagnostics and fingerprint comparisons.
func (m *Manager[T]) Snapshot() *State[T] {
	if m == nil {
		return nil
	}
	return m.state.Load()
}

// Close shuts the Manager down gracefully. Idempotent. After Close
// returns, the channel from Errors() is closed; consumers iterating with
// `for re := range m.Errors()` exit cleanly.
func (m *Manager[T]) Close() error {
	return m.Shutdown(context.Background())
}

// Shutdown cancels owned background work and waits for it to finish, honoring
// ctx while the close continues in the background after a deadline.
// Repeated calls share the close task. Once it finishes, Shutdown returns nil
// even if ctx is already canceled. Callbacks that ignore cancellation can
// retain their worker and snapshots after a timed-out Shutdown; Close waits
// until those callbacks return.
func (m *Manager[T]) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Canceling lifetime signals every background goroutine — reloadLoop,
	// fsnotify watcher and provider watchers —
	// to exit. bgWG.Wait then blocks until they all return.
	m.closeOnce.Do(func() {
		m.lifetimeCancel()
		go m.finishClose()
	})
	select {
	case <-m.closeDone:
		return nil
	default:
	}
	select {
	case <-m.closeDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager[T]) finishClose() {
	m.bgWG.Wait()
	// reloadLoop, the only errorsCh writer, has returned.
	close(m.errorsCh)
	close(m.closeDone)
}

// LoadFile reads one required file (at most 4 MiB), using its extension's codec
// and JSON field tags by default. Unknown fields fail; absent-key defaults,
// typed hooks, Defaulter and field validation run normally. Optional opts may
// customize decoding (e.g. WithDecodeFormat(YAML)), hooks, validators or
// policies. It skips discovery, profiles and environment overrides, starts no
// workers and returns a caller-owned *T.
//
// Errors classify as follows: a missing, non-regular or unreadable file wraps
// ErrProvider (an oversized file also wraps ErrTooLarge); an unknown extension,
// a syntax error, a value that does not decode into T or an unknown key wraps
// ErrDecode; field and validator checks wrap ErrInvalid. Invalid default
// declarations fail before reading the file. Decoder and default hook panics
// return ErrPanic.
func LoadFile[T any](path string, opts ...Option) (_ *T, err error) {
	ctx := context.Background()
	baseOpts := make([]Option, 0, len(opts)+2)
	baseOpts = append(baseOpts,
		func(o *options) { o.skipDiscovery = true },
		WithUnknownFields(UnknownError),
	)
	baseOpts = append(baseOpts, opts...)
	eng, err := newEvalEngine[T](ctx, baseOpts)
	if err != nil {
		return nil, err
	}
	defer recoverPanic(ctx, eng.opts.logger, "assemble", &err)

	tree, err := readAndDecodeSingleFile(eng.opts.fsys, path)
	if err != nil {
		return nil, err
	}
	p := &pipelineState[T]{
		trigger: TriggerInitial,
		reason:  "load-file",
		staged: []stagedLayer{{
			src:  SourceRef{Path: path, Kind: LayerMerge, Priority: scan.BandFileBase},
			data: tree,
		}},
		strictMerge: eng.opts.strict,
		mergeKeys:   eng.opts.mergeKeys,
	}
	if err := eng.runStages(ctx, p); err != nil {
		return nil, err
	}
	return p.target, nil
}

// newEvalEngine prepares a lightweight stateless Manager shell for single-file
// loading without allocating channels, watchers, history rings or redaction plans.
func newEvalEngine[T any](ctx context.Context, opts []Option) (*Manager[T], error) {
	o, hookPlan, defs, _, err := prepareEvalEngine[T](ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Manager[T]{
		opts:          o,
		stages:        defaultStages[T](),
		typedHookPlan: hookPlan,
		tagDefaults:   defs,
		tenant:        o.tenant,
		lifetime:      ctx,
	}, nil
}

func readAndDecodeSingleFile(fsys fs.FS, path string) (map[string]any, error) {
	var (
		file fs.File
		err  error
	)
	if fsys != nil {
		file, err = fsys.Open(path)
	} else {
		file, err = os.Open(path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProvider, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProvider, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s: not a regular file", ErrProvider, path)
	}
	ext := filepath.Ext(path)
	dec, ok := codec.Lookup(codec.LookupExt(ext))
	if !ok {
		return nil, fmt.Errorf("%w: %s: %w: extension %q", ErrDecode, path, codec.ErrUnknownCodec, ext)
	}
	data, err := support.ReadAllMax(file, contracts.DefaultMaxBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrProvider, path, err)
	}
	tree := map[string]any{}
	if len(data) > 0 {
		decoded, err := dec.Decode(data)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrDecode, path, err)
		}
		if decoded != nil {
			tree = confmap.DeepClone(decoded)
		}
	}
	return tree, nil
}
