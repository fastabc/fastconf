package fastconf

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/fastabc/fastconf/confmap"
	"github.com/fastabc/fastconf/internal/provenance"
	"github.com/fastabc/fastconf/internal/secret"
	"go.yaml.in/yaml/v3"
)

// State is an immutable snapshot of the configuration at a point in time.
type State[T any] struct {
	value      *T
	hash       [32]byte
	sources    []SourceRef
	generation uint64
	cause      ReloadCause

	origins         *provenance.Index
	redactor        secret.Redactor
	secretPatterns  []string
	redactionPlan   *secret.Plan
	resolvedSecrets [][]string // sorted immutable input paths resolved by this snapshot
	jsonTree        atomic.Pointer[jsonTreeBox]
}

type jsonTreeBox struct{ value map[string]any }

// Value returns the decoded configuration value. Treat the returned
// pointer as read-only; mutation is undefined behavior.
func (s *State[T]) Value() *T {
	if s == nil {
		return nil
	}
	return s.value
}

// Hash returns the SHA-256 fingerprint of the final typed value encoded as
// the selected decode format (JSON by default, or YAML), after decoding and
// defaults. Undecoded input fields do not affect it. Custom marshalers must
// produce deterministic output that represents all configuration changes.
func (s *State[T]) Hash() [32]byte {
	if s == nil {
		return [32]byte{}
	}
	return s.hash
}

// Sources returns the ordered list of source layers that were merged
// into this snapshot.
func (s *State[T]) Sources() []SourceRef {
	if s == nil {
		return nil
	}
	return slices.Clone(s.sources)
}

// sourceCount returns the layer count without copying the source list.
func (s *State[T]) sourceCount() int {
	if s == nil {
		return 0
	}
	return len(s.sources)
}

// Generation returns a monotonically increasing counter incremented on
// every published value/security-metadata change or rollback. Reloads with
// identical values and resolved-secret paths keep the generation.
func (s *State[T]) Generation() uint64 {
	if s == nil {
		return 0
	}
	return s.generation
}

// Cause returns the reload trigger metadata recorded when this snapshot
// was committed.
func (s *State[T]) Cause() ReloadCause {
	if s == nil {
		return ReloadCause{}
	}
	cause := s.cause
	cause.Revisions = maps.Clone(cause.Revisions)
	return cause
}

// RawPath returns the redacted JSON-encoded value at dottedPath from the
// immutable snapshot tree without mutating shared state. It is safe for
// concurrent use and unaffected by Plan dry-runs or failed reloads.
// Use Unredacted().RawPath for plaintext values.
func (s *State[T]) RawPath(dottedPath string) (json.RawMessage, bool, error) {
	return s.rawPath(dottedPath, s.displayRedactor())
}

func (s *State[T]) rawPath(dottedPath string, redactor secret.Redactor) (json.RawMessage, bool, error) {
	if s == nil || dottedPath == "" {
		return nil, false, nil
	}
	tree, err := s.cachedJSONTree()
	if err != nil {
		return nil, false, fmt.Errorf("%w: encode snapshot view: %w", ErrDecode, err)
	}
	segs := confmap.Split(dottedPath)
	plan := s.secretPlan()
	if redactor != nil && s.value != nil && len(segs) > 1 && plan.AncestorSecret(segs[:len(segs)-1]) {
		return nil, false, nil
	}
	v, ok := confmap.GetValue(tree, segs...)
	if !ok {
		return nil, false, nil
	}
	if redactor != nil && s.value != nil {
		v = plan.RedactPath(segs, v, redactor)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false, fmt.Errorf("%w: marshal path %q: %w", ErrDecode, dottedPath, err)
	}
	return b, true, nil
}

// newState builds an immutable snapshot from the completed pipeline.
func (m *Manager[T]) newState(p *pipelineState[T], hash [32]byte, generation uint64, cause ReloadCause) *State[T] {
	redactionPlan := m.redactionPlan
	// Interfaces may decode to a concrete map or an application-defined type.
	// Resolve the type once per snapshot, before adding per-load secret paths.
	if p.target != nil {
		if typ := reflect.TypeOf(*p.target); typ != reflect.TypeFor[T]() {
			redactionPlan = secret.Compile(typ, m.opts.secretPaths)
		}
	}
	if len(p.resolvedSecrets) > 0 {
		redactionPlan = redactionPlan.WithExactPaths(p.resolvedSecrets)
	}
	return &State[T]{value: p.target, hash: hash, sources: p.sources, generation: generation,
		origins: p.origins, cause: cause, redactor: m.opts.secretRedactor, secretPatterns: m.opts.secretPaths, redactionPlan: redactionPlan, resolvedSecrets: p.resolvedSecrets}
}

// republishState returns a snapshot with the same immutable payload as s but a new
// generation and cause. It is used by rollback, where the value/hash are from a
// retained snapshot but the publication itself is a fresh commit.
func republishState[T any](s *State[T], generation uint64, cause ReloadCause) *State[T] {
	if s == nil {
		return nil
	}
	next := &State[T]{
		value:           s.value,
		hash:            s.hash,
		sources:         slices.Clone(s.sources),
		generation:      generation,
		origins:         s.origins,
		cause:           cause,
		redactor:        s.redactor,
		secretPatterns:  s.secretPatterns,
		redactionPlan:   s.redactionPlan,
		resolvedSecrets: s.resolvedSecrets,
	}
	next.jsonTree.Store(s.jsonTree.Load())
	return next
}

// Map returns the snapshot as a JSON-shaped tree (json struct tags govern
// field names) with secrets masked: fields tagged fc:"secret" and paths
// matched by WithSecretPaths, and resolver-produced paths, displayed through
// WithRedactor. The tree is a fresh copy the caller may modify. Use Unredacted for plaintext.
func (s *State[T]) Map() map[string]any {
	tree, _ := s.viewTree(s.displayRedactor())
	return tree
}

// Dump serializes the redacted view (see Map) as YAML, JSON or TOML with
// deterministic key order, so equal snapshots produce byte-identical output.
func (s *State[T]) Dump(format Format) ([]byte, error) {
	return dumpState(s, format, s.displayRedactor())
}

// Diff returns the per-path differences from s to other. Changes are
// detected on plaintext, so a secret that changed is reported, but the
// Before/After values shown are the redacted ones. Either snapshot may be
// nil (treated as empty). Diff returns nil if either JSON view cannot be encoded.
func (s *State[T]) Diff(other *State[T]) []DiffEntry {
	entries, _ := diagnosticDiff(s, other)
	return entries
}

// Explain lists the layers that wrote path, lowest priority first. Origin
// values for secret paths are masked. It returns nil when provenance was
// not enabled with WithProvenance or nothing wrote path.
func (s *State[T]) Explain(path string) []Origin {
	if s == nil {
		return nil
	}
	origins := s.origins.Explain(path)
	r := s.displayRedactor()
	plan := s.secretPlan()
	for i := range origins {
		if origins[i].Value != nil && (plan.PathHasSecrets(path) ||
			plan.PatternsMatch(path, origins[i].Value)) {
			origins[i].Value = r(path, origins[i].Value)
		}
	}
	return origins
}

// Unredacted gives explicit access to the plaintext views of s.
func (s *State[T]) Unredacted() Unredacted[T] { return Unredacted[T]{s: s} }

// Unredacted exposes a snapshot's plaintext tree. Every call site that
// reaches it is a deliberate decision to handle secrets.
type Unredacted[T any] struct{ s *State[T] }

// Map returns the snapshot tree without masking secrets.
func (u Unredacted[T]) Map() map[string]any {
	tree, _ := u.s.viewTree(nil)
	return tree
}

// Dump serializes the snapshot without masking secrets.
func (u Unredacted[T]) Dump(format Format) ([]byte, error) { return dumpState(u.s, format, nil) }

// RawPath returns the plaintext JSON-encoded value at dottedPath without masking secrets.
func (u Unredacted[T]) RawPath(dottedPath string) (json.RawMessage, bool, error) {
	return u.s.rawPath(dottedPath, nil)
}

func (s *State[T]) displayRedactor() secret.Redactor {
	if s != nil && s.redactor != nil {
		return s.redactor
	}
	return secret.DefaultRedactor
}

// viewTree is the single map[string]any view behind Map, Dump and Diff: a
// private copy of the cached JSON tree, with secret paths passed through
// redactor when it is non-nil. Centralizing here guarantees every view sees
// the same key ordering and redaction policy.
func (s *State[T]) viewTree(redactor secret.Redactor) (map[string]any, error) {
	raw, err := s.cachedJSONTree()
	if err != nil {
		return nil, err
	}
	// Redactors can mutate containers or retain their arguments. Keep the cache
	// private even when returning an unredacted tree (e.g. public Diff entries).
	raw = confmap.DeepClone(raw)
	if redactor == nil || s == nil || s.value == nil {
		return raw, nil
	}
	return s.secretPlan().Apply(raw, redactor), nil
}

// Hand-built internal snapshots also use the same rules; published snapshots
// always carry the manager's immutable plan.
func (s *State[T]) secretPlan() *secret.Plan {
	if s.redactionPlan != nil {
		return s.redactionPlan
	}
	typ := reflect.TypeFor[T]()
	if s.value != nil {
		typ = reflect.TypeOf(*s.value)
	}
	return secret.Compile(typ, s.secretPatterns).WithExactPaths(s.resolvedSecrets)
}

// cachedJSONTree returns a shared read-only JSON view of this immutable value.
// Racing first readers may encode independently; only a successful view is
// retained. Encoding errors remain observable and can be retried by callers.
func (s *State[T]) cachedJSONTree() (map[string]any, error) {
	if s == nil || s.value == nil {
		return nil, nil
	}
	if cached := s.jsonTree.Load(); cached != nil {
		return cached.value, nil
	}
	raw, err := encodeJSONTree(s.value)
	if err != nil {
		return nil, err
	}
	s.jsonTree.CompareAndSwap(nil, &jsonTreeBox{value: raw})
	return s.jsonTree.Load().value, nil
}

// canonicalHash uses the same field rules as the decode bridge. Both encoders
// sort map keys; custom marshalers are responsible for deterministic output.
func canonicalHash[T any](v *T, yamlBridge bool) ([32]byte, error) {
	if yamlBridge {
		buf, err := yaml.Marshal(v)
		if err != nil {
			return [32]byte{}, err
		}
		return sha256.Sum256(buf), nil
	}
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	err := json.NewEncoder(buf).Encode(v)
	if err != nil {
		if buf.Cap() <= jsonBufRetainMax {
			jsonBufPool.Put(buf)
		}
		return [32]byte{}, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	sum := sha256.Sum256(b)
	if buf.Cap() <= jsonBufRetainMax {
		jsonBufPool.Put(buf)
	}
	return sum, nil
}

// encodeJSONTree copies a value into an independent JSON-shaped tree,
// materializing pointers and structs using JSON field names. Snapshots and
// override layers share this conversion, which preserves JSON numbers and
// reports serialization failures; a nil input yields a nil map.
func encodeJSONTree(v any) (map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	buf, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(buf))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// Public aliases preserve the domain types used by snapshot diagnostics.
type (
	// Origin records one source contribution.
	Origin = provenance.Origin
	// ProvenanceLevel controls the granularity of source tracking.
	ProvenanceLevel = provenance.Level
)

// Provenance levels select how much source history is retained.
const (
	ProvenanceOff      = provenance.Off
	ProvenanceTopLevel = provenance.TopLevel
	ProvenanceFull     = provenance.Full
)

// SourceRef identifies a merged source layer.
type SourceRef = provenance.SourceRef

// LayerKind classifies a source layer.
type LayerKind = provenance.LayerKind

// Layer kinds classify the source of a configuration contribution.
const (
	LayerUnknown   = provenance.LayerUnknown
	LayerMerge     = provenance.LayerMerge
	LayerPatch     = provenance.LayerPatch
	LayerProvider  = provenance.LayerProvider
	LayerSecret    = provenance.LayerSecret
	LayerDefault   = provenance.LayerDefault
	LayerGenerator = provenance.LayerGenerator
	LayerOverride  = provenance.LayerOverride
)
