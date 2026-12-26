package fastconf

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/fcerr"
	"github.com/fastabc/fastconf/internal/scan"
	"github.com/fastabc/fastconf/internal/typeinfo"
)

// Diagnostic rank offsets for non-file layers. Precedence is determined by
// layerClass, then in-class priority; these offsets do not bound user priorities.
const (
	rankOffsetGenerator = 7000
	rankOffsetProvider  = 8000
	rankOffsetOverride  = 9000

	rankSecretResolved = rankOffsetOverride + 500
	rankTagDefault     = -1 // Below every input layer.
)

// layerClass fixes the precedence between source categories. A priority
// only orders layers within one class, so no priority value can lift a
// provider above an override or a generator above a provider.
type layerClass uint8

const (
	classFile layerClass = iota
	classGenerator
	classProvider
	classOverride
)

func compareLayers(a, b stagedLayer) int {
	return cmp.Or(cmp.Compare(a.class, b.class), cmp.Compare(a.classPriority, b.classPriority))
}

// stagedLayer is an assembled input consumed by the shared reload/preview pipeline.
// File bytes are decoded only when the pipeline runs. Afterwards exactly one of
// data (owned), cachedLayer (borrowed file data) or canonical patch bytes is set.
// Layers sort by class, then classPriority, then declaration order; src.Priority is
// the diagnostic rank (source offset plus local priority).
type stagedLayer struct {
	src           SourceRef
	class         layerClass
	classPriority int
	data          map[string]any
	cachedLayer   *decodedLayer
	bytes         []byte // discovered source bytes; canonical JSON for decoded patch layers
	// fileSum is the sha256 of a file layer's bytes; zero for layers that do
	// not come from a file (providers, generators, overrides).
	fileSum [32]byte
}

type assemblyResult struct {
	staged       []stagedLayer
	strictMerge  bool
	appendSlices bool
	mergeKeys    map[string]string
	// inputFingerprint identifies the inputs when every layer is a file and
	// nothing else can change the result (see computeInputFingerprint); zero
	// otherwise.
	inputFingerprint [32]byte
	codecGeneration  uint64
}

type rootMetaSettings struct {
	metaSum      [32]byte
	appendSlices bool
	mergeKeys    map[string]string
}

// assembleForPlan loads and orders layers for a preview, without publication.
// hostnameOverride pins hostname-derived axes for Plan; empty uses the OS hostname.
// Extra override layers sort by class/priority with declaration order breaking ties.
// A preview may add decoded layers to the writer-owned cache but never evicts
// entries: its hypothetical hostname or inputs can select different files, and
// the live reload set must stay cached.
func (m *Manager[T]) assembleForPlan(ctx context.Context, hostnameOverride string, extra ...stagedLayer) (assemblyResult, error) {
	return m.assembleInputs(ctx, hostnameOverride, nil, [32]byte{}, true, extra...)
}

// assembleForReload assembles a live reload. onDir subscribes discovered
// directories; acceptedInputFingerprint permits the live-input shortcut, and a zero
// fingerprint forces decoding. The layer cache is trimmed to this reload's files.
func (m *Manager[T]) assembleForReload(ctx context.Context, hostnameOverride string, onDir func(string), acceptedInputFingerprint [32]byte, extra ...stagedLayer) (assemblyResult, error) {
	return m.assembleInputs(ctx, hostnameOverride, onDir, acceptedInputFingerprint, false, extra...)
}

// assembleInputs is shared by live reloads and previews. onDir is provided
// only for live reloads; previews must not subscribe to directories chosen by
// their hypothetical hostname/profile inputs. preview leaves cache eviction to
// the next live reload.
func (m *Manager[T]) assembleInputs(ctx context.Context, hostnameOverride string, onDir func(string), acceptedInputFingerprint [32]byte, preview bool, extra ...stagedLayer) (assemblyResult, error) {
	if err := ctx.Err(); err != nil {
		return assemblyResult{}, err
	}
	codecGeneration := codec.Generation()

	// Explicit merge keys also apply to provider and generator layers when
	// discovery is disabled. Discovery combines them with directory metadata.
	meta := rootMetaSettings{mergeKeys: m.opts.mergeKeys}
	var staged []stagedLayer
	strictMerge := m.opts.strict
	if !m.opts.skipDiscovery {
		scanOpt, discovered, err := m.resolveDiscovery(ctx, hostnameOverride)
		if err != nil {
			return assemblyResult{}, discoveryError(err)
		}
		meta = discovered
		strictMerge = scanOpt.Strict
		scanOpt.OnDir = onDir
		staged, err = m.assembleFileLayers(scanOpt)
		if err != nil {
			return assemblyResult{}, discoveryError(err)
		}
	}
	generatorLayers, err := m.assembleGeneratorLayers(ctx)
	if err != nil {
		return assemblyResult{}, err
	}
	staged = append(staged, generatorLayers...)
	providerLayers, err := m.assembleProviderLayers(ctx)
	if err != nil {
		return assemblyResult{}, err
	}
	staged = append(staged, providerLayers...)
	staged = append(staged, extra...)
	if len(staged) == 0 {
		return assemblyResult{}, fcerr.ErrNoSources
	}
	slices.SortStableFunc(staged, compareLayers)
	result := assemblyResult{
		staged:           staged,
		strictMerge:      strictMerge,
		appendSlices:     meta.appendSlices,
		mergeKeys:        meta.mergeKeys,
		inputFingerprint: m.computeInputFingerprint(staged, meta.metaSum, codecGeneration),
		codecGeneration:  codecGeneration,
	}
	if result.inputFingerprint == ([32]byte{}) || result.inputFingerprint != acceptedInputFingerprint {
		if preview {
			// A failed preview may already have admitted files before the error.
			m.layerCache.previewed = true
			err = m.decodeStagedFiles(ctx, staged)
		} else {
			err = m.decodeFileLayers(ctx, staged)
		}
		if err != nil {
			return result, err
		}
		if codecGeneration != codec.Generation() {
			result.inputFingerprint = [32]byte{}
		}
	} else if !preview && m.layerCache.previewed {
		// An identical live input skips decoding, not the cleanup owed by Plan.
		m.layerCache.retain(staged)
	}
	return result, nil
}

func (m *Manager[T]) resolveDiscovery(ctx context.Context, hostnameOverride string) (scan.Options, rootMetaSettings, error) {
	scanOpt := scan.Options{
		Strict: m.opts.strict,
		FS:     m.opts.fsys,
	}
	var metaOut rootMetaSettings
	metaBytes, err := scan.LoadMeta(m.opts.fsys, m.opts.dir)
	if err != nil {
		return scanOpt, metaOut, err
	}
	metaOut.metaSum = sha256.Sum256(metaBytes)
	meta, keys, err := m.metaKeys.getOrParse(metaBytes, metaOut.metaSum, m.opts.mergeKeys)
	if err != nil {
		return scanOpt, metaOut, err
	}
	if len(metaBytes) > 0 {
		meta.ApplyTo(&scanOpt)
		metaOut.appendSlices = meta.Spec.AppendSlices
	}
	metaOut.mergeKeys = keys
	// Compose the active profile set; the global match expression applies
	// to whichever set was resolved.
	if names := m.opts.activeProfiles(meta.Spec.ProfileEnv, meta.Spec.DefaultProfile); len(names) > 0 {
		scanOpt.Profiles = slices.Clone(names)
		scanOpt.GlobalMatch = m.opts.profileMatch
	}

	// Resolve multi-axis overlays. Plan callers on CI runners can pin
	// the hostname via WithPlanHostname so
	// that the resulting diff is against the target environment, not the
	// runner.
	hostFn := os.Hostname
	if hostnameOverride != "" {
		override := hostnameOverride
		hostFn = func() (string, error) { return override, nil }
	}
	extras, axisErrs := scan.ResolveAxes(m.opts.axes, hostFn)
	for _, e := range axisErrs {
		m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf: hostname resolution failed; axis skipped", slog.String("axis", e.Axis), slog.Any("err", e.Err))
	}
	scanOpt.AxisOverlays = append(scanOpt.AxisOverlays, extras...)
	return scanOpt, metaOut, nil
}

func (m *Manager[T]) assembleFileLayers(scanOpt scan.Options) ([]stagedLayer, error) {
	staged := make([]stagedLayer, 0, 8)
	for layer, err := range scan.Scan(m.opts.dir, scanOpt) {
		if err != nil {
			return nil, err
		}
		src := SourceRef{
			Path:     layer.Path,
			Kind:     mapLayerKind(layer.Kind),
			Profile:  layer.Profile,
			Priority: layer.Priority,
			Codec:    layer.Codec,
		}
		staged = append(staged, stagedLayer{src: src, classPriority: src.Priority, bytes: layer.Bytes, fileSum: sha256.Sum256(layer.Bytes)})
	}
	return staged, nil
}

// decodeFileLayers trims the layer cache to the files of this live reload,
// then materializes their discovered bytes after the input shortcut.
func (m *Manager[T]) decodeFileLayers(ctx context.Context, staged []stagedLayer) error {
	m.layerCache.retain(staged)
	return m.decodeStagedFiles(ctx, staged)
}

// decodeStagedFiles materializes discovered file bytes through the layer cache
// without evicting other entries. Plans call it directly, even when their
// inputs match the published snapshot.
func (m *Manager[T]) decodeStagedFiles(ctx context.Context, staged []stagedLayer) error {
	for i := range staged {
		l := &staged[i]
		if l.fileSum == ([32]byte{}) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if l.src.Kind == LayerPatch {
			raw, err := codec.DecodeAny(l.src.Codec, l.bytes)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", fcerr.ErrDecode, l.src.Path, err)
			}
			patch, err := confmap.PatchBytesFromAny(raw)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", fcerr.ErrMerge, l.src.Path, err)
			}
			l.bytes = patch
		} else {
			codecGeneration := codec.Generation()
			dec, err := codec.For(l.src.Codec)
			if err != nil {
				return fmt.Errorf("%w: %w", fcerr.ErrDecode, err)
			}
			layer := scan.Layer{Path: l.src.Path, Codec: l.src.Codec, Bytes: l.bytes}
			raw, err := m.layerCache.getOrDecode(layer, l.fileSum, dec, codecGeneration)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", fcerr.ErrDecode, l.src.Path, err)
			}
			l.cachedLayer = raw
			l.bytes = nil
		}
	}
	return nil
}

func (m *Manager[T]) assembleGeneratorLayers(ctx context.Context) ([]stagedLayer, error) {
	staged := make([]stagedLayer, 0, len(m.opts.generators))
	for _, g := range m.opts.generators {
		srcs, err := g.Generate(ctx)
		if err != nil {
			return nil, sourceError("generator", g.Name(), err)
		}
		for _, gs := range srcs {
			dec, derr := codec.For(gs.Codec)
			if derr != nil {
				return nil, fmt.Errorf("%w: generator %q codec %q: %w", fcerr.ErrDecode, g.Name(), gs.Codec, derr)
			}
			raw, derr := dec.Decode(gs.Data)
			if derr != nil {
				return nil, fmt.Errorf("%w: generator %q: %w", fcerr.ErrDecode, g.Name(), derr)
			}
			staged = append(staged, stagedLayer{
				src: SourceRef{
					Path:     "gen://" + g.Name() + "/" + gs.Name,
					Kind:     LayerGenerator,
					Priority: rankOffsetGenerator + gs.Priority,
					Codec:    gs.Codec,
				},
				class:         classGenerator,
				classPriority: gs.Priority,
				data:          confmap.DeepClone(raw),
			})
		}
	}
	return staged, nil
}

func (m *Manager[T]) assembleProviderLayers(ctx context.Context) ([]stagedLayer, error) {
	if len(m.opts.providers) == 0 {
		return nil, nil
	}
	staged := make([]stagedLayer, 0, len(m.opts.providers))
	for _, e := range m.opts.providers {
		p := e.provider
		snap, err := p.Load(ctx)
		if err != nil {
			return nil, sourceError("provider", p.Name(), err)
		}
		// Clone unless the provider explicitly transferred ownership of a fresh map.
		if !snap.Owned {
			snap.Map = confmap.DeepClone(snap.Map)
		}
		if snap.Map == nil {
			snap.Map = map[string]any{}
		}
		if snap.Stale {
			m.opts.logger.LogAttrs(ctx, slog.LevelWarn, "fastconf provider snapshot stale", slog.String("provider", p.Name()), slog.String("revision", snap.Revision))
		}
		staged = append(staged, stagedLayer{
			src: SourceRef{
				Path:     "provider://" + p.Name(),
				Kind:     LayerProvider,
				Priority: rankOffsetProvider + e.info.Priority,
				Revision: snap.Revision,
				Stale:    snap.Stale,
			},
			class:         classProvider,
			classPriority: e.info.Priority,
			data:          snap.Map,
		})
	}
	return staged, nil
}

// sourceError classifies a provider or generator failure. Cancellation is
// returned unwrapped so a Reload(ctx) timeout is not classified as a source
// failure: errors.Is(err, ErrProvider) stays false, while errors.Is(err,
// context.Canceled / DeadlineExceeded) works either way.
func sourceError(kind, name string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %s %q: %w", fcerr.ErrProvider, kind, name, err)
}

// discoveryError classifies file discovery failures without replacing existing sentinels.
func discoveryError(err error) error {
	if errors.Is(err, fcerr.ErrFastConf) {
		return err
	}
	return fmt.Errorf("%w: %w", fcerr.ErrDecode, err)
}

// mapLayerKind translates an internal scan.Kind into the public
// LayerKind enum reported via SourceRef.
func mapLayerKind(k scan.Kind) LayerKind {
	switch k {
	case scan.KindMerge:
		return LayerMerge
	case scan.KindPatch:
		return LayerPatch
	default:
		return LayerUnknown
	}
}

// Bound admission by entry count and source-byte weight. This is not a decoded
// heap/RSS limit: codecs may expand documents. Oversized documents still load.
const (
	maxCachedLayers      = 512
	maxCachedSourceBytes = 16 << 20
)

type layerCacheKey struct {
	path, codec string
}

// layerCache is owned by the single writer, shared by Reload and Plan. Only
// live reloads evict (retain); previews may admit entries, which the next live
// reload drops if its own scan does not use them. File bytes are always read
// by discovery; mtime and size never bypass hashing.
type layerCache struct {
	entries     map[layerCacheKey]*decodedLayer
	sourceBytes int
	previewed   bool // a Plan may have admitted entries since the last live scan
}

// decodedLayer payload is immutable after decoding. Only a cloneTree may enter
// merge, whose output can alias its layer inputs. active is writer-owned cache bookkeeping.
type decodedLayer struct {
	sum             [32]byte
	codecGeneration uint64
	tree            map[string]any
	sourceBytes     int
	active          bool
}

func (l *decodedLayer) cloneTree() map[string]any { return confmap.DeepClone(l.tree) }

// retain releases paths absent from this live reload's scan; previews never
// call it. During decoding, active entries
// are never evicted to admit another path: a sequential scan larger than the
// cache must not evict every hit before it is visited.
func (c *layerCache) retain(layers []stagedLayer) {
	c.previewed = false
	if len(c.entries) == 0 {
		return
	}
	for _, entry := range c.entries {
		entry.active = false
	}
	for _, l := range layers {
		if l.fileSum != ([32]byte{}) && l.src.Kind != LayerPatch {
			if entry := c.entries[layerCacheKey{l.src.Path, l.src.Codec}]; entry != nil {
				entry.active = true
			}
		}
	}
	for key, entry := range c.entries {
		if !entry.active {
			c.sourceBytes -= entry.sourceBytes
			delete(c.entries, key)
		}
	}
}

func (c *layerCache) getOrDecode(layer scan.Layer, sum [32]byte, dec contracts.Decoder, codecGeneration uint64) (*decodedLayer, error) {
	key := layerCacheKey{layer.Path, layer.Codec}
	if cached := c.entries[key]; cached != nil && cached.sum == sum && cached.codecGeneration == codecGeneration {
		return cached, nil
	}
	raw, err := dec.Decode(layer.Bytes)
	if err != nil {
		return nil, err
	}
	entry := &decodedLayer{sum: sum, codecGeneration: codecGeneration, tree: raw, sourceBytes: len(layer.Bytes)}
	if old := c.entries[key]; old != nil {
		c.sourceBytes -= old.sourceBytes
		delete(c.entries, key)
	}
	if len(c.entries) >= maxCachedLayers || entry.sourceBytes > maxCachedSourceBytes-c.sourceBytes {
		return entry, nil
	}
	if c.entries == nil {
		c.entries = make(map[layerCacheKey]*decodedLayer)
	}
	c.entries[key] = entry
	c.sourceBytes += entry.sourceBytes
	return entry, nil
}

// metaKeysCache caches both the parsed root _meta.yaml and the combined
// merge-key table keyed by content SHA-256, avoiding repeated yaml.Unmarshal
// across reloads and Plans when _meta.yaml is unchanged.
type metaKeysCache struct {
	sum  [32]byte
	meta scan.MetaFile
	keys map[string]string
	set  bool
}

func (c *metaKeysCache) getOrParse(metaBytes []byte, sum [32]byte, extraKeys map[string]string) (scan.MetaFile, map[string]string, error) {
	if c.set && c.sum == sum {
		return c.meta, c.keys, nil
	}
	meta, err := scan.ParseMeta(metaBytes)
	if err != nil {
		return meta, nil, fmt.Errorf("%w: _meta.yaml: %v", fcerr.ErrDecode, err)
	}
	// Programmatic entries (WithMergeKeys) win on conflict.
	keys := maps.Clone(meta.Spec.MergeKeys)
	if keys == nil && len(extraKeys) > 0 {
		keys = make(map[string]string, len(extraKeys))
	}
	maps.Copy(keys, extraKeys)
	c.sum, c.meta, c.keys, c.set = sum, meta, keys, true
	return meta, keys, nil
}

var customEncodingTypes = []reflect.Type{
	reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](),
	reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler](),
}

// YAML hooks are matched by method name, not interface, so every YAML library
// (gopkg.in/yaml.v3, go.yaml.in/yaml/v3, v4, ...) counts.
var customEncodingYAMLMethods = []string{"MarshalYAML", "UnmarshalYAML"}

// Inspect once per manager. Nested hooks can make identical file inputs
// produce different typed values, so they disable the input shortcut.
func hasCustomEncoding(t reflect.Type) bool {
	return typeinfo.Reaches(t, func(t reflect.Type) bool {
		for _, typ := range []reflect.Type{t, reflect.PointerTo(t)} {
			for _, iface := range customEncodingTypes {
				if typ.Implements(iface) {
					return true
				}
			}
			for _, name := range customEncodingYAMLMethods {
				if _, ok := typ.MethodByName(name); ok {
					return true
				}
			}
		}
		return false
	})
}

// computeInputFingerprint hashes ordered file inputs, metadata and codec generation.
// Non-file layers, user code and observers disable this shortcut; see
// docs/design/perf.md for the full eligibility rules.
func (m *Manager[T]) computeInputFingerprint(staged []stagedLayer, metaSum [32]byte, codecGeneration uint64) [32]byte {
	o := &m.opts
	// A concurrent registration may have changed a decoder during assembly.
	// Do not stamp that mixed result with the newer registry generation.
	if codecGeneration != codec.Generation() {
		return [32]byte{}
	}
	if len(o.transforms) > 0 || len(o.secretResolvers) > 0 || len(o.typedHooks) > 0 ||
		len(o.validators) > 0 || len(o.policies) > 0 || (o.applyOnEqual && o.applier != nil) || m.hasStageDependentObserver() {
		return [32]byte{}
	}
	if m.hasDefaulter || m.customEncoding {
		return [32]byte{}
	}
	for _, l := range staged {
		if l.fileSum == ([32]byte{}) {
			return [32]byte{}
		}
	}
	buf := make([]byte, 0, 64+len(staged)*96)
	buf = append(buf, metaSum[:]...)
	buf = binary.LittleEndian.AppendUint64(buf, codecGeneration)
	for _, l := range staged {
		buf = append(append(buf, l.src.Path...), 0)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(int64(l.src.Priority)))
		buf = append(append(buf, l.src.Profile...), 0)
		buf = append(append(buf, l.src.Codec...), 0)
		buf = append(buf, l.fileSum[:]...)
	}
	return sha256.Sum256(buf)
}
