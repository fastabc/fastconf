package fastconf

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/providers/source"
)

type redactionCfg struct {
	Name string `json:"name" yaml:"name"`
	DB   struct {
		DSN      string `json:"dsn" yaml:"dsn"`
		Password string `json:"password" yaml:"password" fc:"secret"`
	} `json:"db" yaml:"db"`
	Token string `json:"token" yaml:"token" fc:"secret"`
}

func TestState_MapRedactsSecrets(t *testing.T) {
	mgr, err := New[redactionCfg](context.Background(),
		WithFS(emptyFS()),
		WithProvider(source.NewBytes("a", "yaml", []byte("name: app\ndb:\n  dsn: real-dsn\n  password: hunter2\ntoken: tok-abc\n"))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	out := mgr.Snapshot().Map()
	db, _ := out["db"].(map[string]any)
	if db["password"] != "***REDACTED***" {
		t.Fatalf("password not redacted: %v", db["password"])
	}
	if db["dsn"] != "real-dsn" {
		t.Fatalf("dsn should not be redacted: %v", db["dsn"])
	}
	if out["token"] != "***REDACTED***" {
		t.Fatalf("token not redacted: %v", out["token"])
	}
}

func TestRedactor_CustomFn(t *testing.T) {
	mgr, err := New[redactionCfg](context.Background(),
		WithFS(emptyFS()),
		WithProvider(source.NewBytes("a", "yaml", []byte("name: app\ndb:\n  dsn: x\n  password: hunter2\ntoken: t\n"))),
		WithRedactor(func(path string, _ any) any { return "<" + path + ">" }),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	out := mgr.Snapshot().Map()
	db := out["db"].(map[string]any)
	if db["password"] != "<db.password>" {
		t.Fatalf("custom redactor not honored: %v", db["password"])
	}
}

type TaggedSecretEmbed struct {
	Token string `json:"token" yaml:"token" fc:"secret"`
}

type taggedSecretCfg struct {
	TaggedSecretEmbed `json:"creds" yaml:"creds"`
}

func TestSecret_TaggedAnonymousEmbedUsesTaggedPath(t *testing.T) {
	mgr, err := New[taggedSecretCfg](context.Background(),
		WithFS(emptyFS()),
		WithProvider(source.NewBytes("a", "yaml", []byte("creds:\n  token: hunter2\n"))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	out := mgr.Snapshot().Map()
	creds, _ := out["creds"].(map[string]any)
	if creds["token"] != "***REDACTED***" {
		t.Fatalf("tagged anonymous token not redacted: %v", creds["token"])
	}
}

type secretResolverConfig struct {
	DB struct {
		DSN string `json:"dsn"`
	} `json:"db"`
	Token string `json:"token"`
}

// fakeResolver recognises strings prefixed with "enc:" and returns the
// suffix as plaintext (or an error for the suffix "BOOM").
type fakeResolver struct {
	calls int
}

func (f *fakeResolver) Recognize(v string) (SecretRef, bool) {
	if strings.HasPrefix(v, "enc:") {
		return SecretRef{Scheme: "fake", Body: v[4:]}, true
	}
	return SecretRef{}, false
}

func (f *fakeResolver) Resolve(_ context.Context, ref SecretRef) (string, error) {
	f.calls++
	if ref.Body == "BOOM" {
		return "", errors.New("resolver-failed")
	}
	return ref.Body, nil
}

func TestSecretResolver_DecryptsBeforeDecode(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{
			Data: []byte(`
db:
  dsn: "enc:postgres://prod"
token: "enc:s3cret"
`),
		},
	}
	r := &fakeResolver{}
	mgr, err := New[secretResolverConfig](context.Background(),
		WithFS(fs),
		WithSecretResolver(r),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	got := mgr.Get()
	if got.DB.DSN != "postgres://prod" {
		t.Fatalf("dsn got %q", got.DB.DSN)
	}
	if got.Token != "s3cret" {
		t.Fatalf("token got %q", got.Token)
	}
	if r.calls != 2 {
		t.Fatalf("expected 2 resolver calls, got %d", r.calls)
	}
}

func TestSecretResolver_FailureSafe(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(`token: "enc:BOOM"`)},
	}
	_, err := New[secretResolverConfig](context.Background(),
		WithFS(fs),
		WithSecretResolver(&fakeResolver{}),
	)
	if err == nil {
		t.Fatal("expected error on resolver failure")
	}
	if !errors.Is(err, ErrTransform) {
		t.Fatalf("expected ErrTransform, got %v", err)
	}
}

func TestSecretResolver_NoopWhenNotConfigured(t *testing.T) {
	fs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(`token: "enc:literal-string"`)},
	}
	mgr, err := New[secretResolverConfig](context.Background(), WithFS(fs))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().Token; got != "enc:literal-string" {
		t.Fatalf("without resolver, value should pass through verbatim: got %q", got)
	}
}

const jsonSecretCanary = "json-secret-canary-7421"

type JSONSecretEmbedded struct {
	Embedded string `fc:"secret"`
}
type jsonSecretLeaf struct {
	Password string `fc:"secret"`
	Public   string
}
type jsonSecretOutput struct {
	JSONSecretEmbedded
	Password string `fc:"secret"`
	YAMLOnly string `yaml:"alias" fc:"secret"`
	Conflict string `json:"wire" yaml:"other" fc:"secret"`
	Dotted   string `json:"literal.dot" fc:"secret"`
	EmptyTag string `json:",omitempty" fc:"secret"`
	Ignored  string `json:"-" fc:"secret"`
	Nested   *jsonSecretLeaf
	List     [][]*jsonSecretLeaf
	Map      map[string][]jsonSecretLeaf
	Public   string
}

func TestSecretJSONOutputNames(t *testing.T) {
	leaf := jsonSecretLeaf{Password: jsonSecretCanary, Public: "visible"}
	value := jsonSecretOutput{
		JSONSecretEmbedded: JSONSecretEmbedded{jsonSecretCanary},
		Password:           jsonSecretCanary, YAMLOnly: jsonSecretCanary, Conflict: jsonSecretCanary,
		Dotted: jsonSecretCanary, EmptyTag: jsonSecretCanary, Ignored: jsonSecretCanary,
		Nested: &leaf, List: [][]*jsonSecretLeaf{{&leaf}}, Map: map[string][]jsonSecretLeaf{"a": {leaf}}, Public: "visible",
	}
	assertSecretOutputs(t, value)
}

func TestSecretYAMLProvenance(t *testing.T) {
	type credentials struct {
		Token string `json:"token" yaml:"token" fc:"secret"`
	}
	type config struct {
		Password    string      `json:"-" yaml:"password" fc:"secret"`
		Credentials credentials `json:"credentials" yaml:",inline"`
		Public      string      `json:"public" yaml:"public"`
	}
	m, err := New[config](context.Background(), WithFS(emptyFS()),
		WithProvider(source.NewBytes("input", "yaml", []byte("password: hidden\ntoken: hidden\npublic: visible\n"))),
		WithDecodeFormat(YAML), WithProvenance(ProvenanceFull))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Get().Password != "hidden" || m.Get().Credentials.Token != "hidden" {
		t.Fatal("YAML secret fields were not loaded")
	}
	for _, path := range []string{"password", "token"} {
		origins := m.Snapshot().Explain(path)
		if len(origins) != 1 || origins[0].Value != "***REDACTED***" {
			t.Errorf("%s provenance was not redacted: %+v", path, origins)
		}
	}
	if origins := m.Snapshot().Explain("public"); len(origins) != 1 || origins[0].Value != "visible" {
		t.Fatalf("public provenance changed: %+v", origins)
	}
}

type jsonOpaqueSecret struct {
	Password string `fc:"secret"`
}

func (v jsonOpaqueSecret) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"unexpected": v.Password})
}

func TestSecretOpaqueMarshalerFailsClosed(t *testing.T) {
	assertSecretOutputs(t, struct {
		Opaque jsonOpaqueSecret
		Public string
	}{jsonOpaqueSecret{jsonSecretCanary}, "visible"})
}

type textOpaqueSecret struct {
	Password string `fc:"secret"`
}

func (v textOpaqueSecret) MarshalText() ([]byte, error) {
	return []byte(v.Password), nil
}

func TestSecretOpaqueTextMarshalerFailsClosed(t *testing.T) {
	assertSecretOutputs(t, struct {
		Opaque textOpaqueSecret
		Public string
	}{textOpaqueSecret{jsonSecretCanary}, "visible"})
}

type jsonSecretShadow struct {
	Public string `fc:"secret"`
}
type jsonSecretDominant struct {
	jsonSecretShadow
	Public   string
	Password string `fc:"secret"`
}

func TestSecretShadowedFieldDoesNotMaskPublicWinner(t *testing.T) {
	assertSecretOutputs(t, jsonSecretDominant{jsonSecretShadow{jsonSecretCanary}, "visible", jsonSecretCanary})
}

func TestSecretPreviewAndReporterAreSafe(t *testing.T) {
	type cfg struct {
		Password string `fc:"secret"`
	}
	fs := fstest.MapFS{"conf.d/base/00.json": &fstest.MapFile{Data: []byte(`{"Password":"old-secret"}`)}}
	events := make(chan Committed, 1)
	m, err := New[cfg](context.Background(), WithFS(fs), WithObserver(observerFunc(func(_ context.Context, e Event) {
		if c, ok := e.(Committed); ok && c.Prev != 0 {
			events <- c
		}
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	before := m.Snapshot()
	fs["conf.d/base/00.json"] = &fstest.MapFile{Data: []byte(`{"Password":"` + jsonSecretCanary + `"}`)}
	plan, err := m.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.Snapshot() != before {
		t.Fatal("preview published")
	}
	check := func(entries []DiffEntry) {
		t.Helper()
		if len(entries) != 1 || entries[0].Path != "Password" {
			t.Fatal("secret-only change disappeared")
		}
		if entries[0].Before != "***REDACTED***" || entries[0].After != "***REDACTED***" {
			t.Fatal("diagnostic diff exposed a secret")
		}
	}
	check(plan.Diff)
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		check(e.Diff())
	case <-time.After(2 * time.Second):
		t.Fatal("reporter did not receive committed change")
	}
	if m.Get().Password != jsonSecretCanary {
		t.Fatal("business value was redacted")
	}
}

func assertSecretOutputs[T any](t *testing.T, value T) {
	t.Helper()
	m, err := New[T](context.Background(), WithFS(emptyFS()),
		WithProvider(source.NewBytes("input", "json", []byte(`{}`))),
		WithValidator(func(out *T) error { *out = value; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	raw, err := json.Marshal(m.Get())
	if err != nil || !strings.Contains(string(raw), jsonSecretCanary) {
		t.Fatal("business value lost its secret")
	}
	for _, tree := range []map[string]any{m.Snapshot().Map(), m.Snapshot().Map()} {
		b, _ := json.Marshal(tree)
		if strings.Contains(string(b), jsonSecretCanary) {
			t.Fatal("safe tree exposed secret")
		}
		if tree["Public"] != "visible" {
			t.Fatal("ordinary field changed")
		}
	}
	for _, format := range []Format{JSON, YAML, TOML} {
		b, err := m.Snapshot().Dump(format)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), jsonSecretCanary) {
			t.Fatalf("%s exposed secret", format)
		}
	}
}

// TestSecretPathsRedactMapTypedConfig verifies that a map-typed Manager has no
// struct tags, so WithSecretPaths is the only way its secrets get masked.
func TestSecretPathsRedactMapTypedConfig(t *testing.T) {
	fs := fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("db:\n  host: h\n  password: hunter2\n")}}
	mgr, err := New[map[string]any](context.Background(), WithFS(fs), WithSecretPaths("*.password"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	st := mgr.Snapshot()
	db, _ := st.Map()["db"].(map[string]any)
	if db["password"] != "***REDACTED***" || db["host"] != "h" {
		t.Fatalf("Redacted() = %v; want password masked, host kept", db)
	}
	out, err := st.Dump(JSON)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "hunter2") {
		t.Fatalf("redacted Dump leaked secret: %s", out)
	}
	if got := (*mgr.Get())["db"].(map[string]any)["password"]; got != "hunter2" {
		t.Fatalf("Get() must stay unredacted, got %v", got)
	}
}

func TestSecretPathsDottedMapKeyProvenance(t *testing.T) {
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("api.v1:\n  password: hunter2\n")}}),
		WithSecretPaths("*.password"), WithProvenance(ProvenanceFull),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	st := m.Snapshot()
	if got := st.Map()["api.v1"].(map[string]any)["password"]; got != "***REDACTED***" {
		t.Fatalf("Map password = %v", got)
	}
	origins := st.Explain("api.v1.password")
	if len(origins) != 1 || origins[0].Value != "***REDACTED***" {
		t.Fatalf("Explain exposed a wildcard-matched secret: %+v", origins)
	}
}

func TestSecretResolver_ListElementProvenancePath(t *testing.T) {
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("list: [enc:private]\n")}}),
		WithSecretResolver(&fakeResolver{}), WithProvenance(ProvenanceFull), WithSecretPaths("list.0"),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	origins := m.Snapshot().Explain("list.0")
	if len(origins) != 1 || origins[0].Source.Path != "secret://fake" {
		t.Fatalf("numeric list path origins: %+v", origins)
	}
	if got := m.Snapshot().Map()["list"].([]any)[0]; got != "***REDACTED***" {
		t.Fatalf("list secret leaked: %v", got)
	}
	if got := m.Snapshot().Explain("list.[0]"); len(got) != 0 {
		t.Fatalf("bracket path still present: %+v", got)
	}
}

func TestSecretResolver_SingleResolverOption(t *testing.T) {
	m, err := New[map[string]string](context.Background(), WithFS(fstest.MapFS{
		"conf.d/base/app.yaml": {Data: []byte("token: enc:private\n")},
	}), WithSecretResolver(&fakeResolver{}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.Get() == nil || (*m.Get())["token"] != "private" {
		t.Fatalf("%v", m.Get())
	}
}

func TestInterfaceResolvedSecretsStayRedacted(t *testing.T) {
	for _, format := range []Format{JSON, YAML} {
		t.Run(format.String(), func(t *testing.T) {
			plain := "private-first"
			res, err := PrefixSecretResolver("test", "ref:", func(context.Context, string) (string, error) { return plain, nil })
			if err != nil {
				t.Fatal(err)
			}
			m, err := New[any](context.Background(), WithFS(emptyFS()),
				WithProvider(source.NewBytes("config", "json", []byte(`{"token":"ref:test","public":"visible"}`))),
				WithDecodeFormat(format), WithProvenance(ProvenanceFull), WithHistory(2),
				WithSecretResolver(res))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = m.Close() }()
			check := func(s *State[any]) {
				t.Helper()
				if got := s.Map(); got["token"] != "***REDACTED***" || got["public"] != "visible" {
					t.Fatalf("unsafe map: %v", got)
				}
				for _, f := range []Format{JSON, YAML, TOML} {
					b, err := s.Dump(f)
					if err != nil || strings.Contains(string(b), "private-") {
						t.Fatalf("unsafe dump: %s (%v)", b, err)
					}
				}
				for _, o := range s.Explain("token") {
					if o.Value != nil && o.Value != "***REDACTED***" {
						t.Fatalf("unsafe origin: %+v", o)
					}
				}
			}
			before := m.Snapshot()
			check(before)
			if before.Unredacted().Map()["token"] != plain {
				t.Fatal("plaintext access changed")
			}
			plain = "private-second"
			preview, err := m.Plan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			check(preview.Proposed)
			if err := m.Reload(context.Background()); err != nil {
				t.Fatal(err)
			}
			check(m.Snapshot())
			for _, diff := range [][]DiffEntry{preview.Diff, before.Diff(m.Snapshot())} {
				if len(diff) != 1 || diff[0].Before != "***REDACTED***" || diff[0].After != "***REDACTED***" {
					t.Fatalf("unsafe diff: %+v", diff)
				}
			}
			if err := m.History().Rollback(context.Background(), before); err != nil {
				t.Fatal(err)
			}
			check(m.Snapshot())
		})
	}
}

// A reference shared by several paths is resolved once per reload; every path
// still gets the plaintext and its own secret origin.
func TestSecretResolver_ResolvesSharedRefOncePerReload(t *testing.T) {
	r := &fakeResolver{}
	m, err := New[map[string]any](context.Background(),
		WithFS(fstest.MapFS{"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte(
			"a: {dsn: enc:shared}\nb: {dsn: enc:shared}\nc: enc:other\n")}}),
		WithSecretResolver(r), WithProvenance(ProvenanceFull))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if r.calls != 2 {
		t.Fatalf("resolver calls = %d; want 2 (one per distinct ref)", r.calls)
	}
	for _, path := range []string{"a.dsn", "b.dsn"} {
		o := m.Snapshot().Explain(path)
		if len(o) == 0 || o[len(o)-1].Source.Path != "secret://fake" {
			t.Fatalf("%s origins = %+v; want secret://fake last", path, o)
		}
	}
	got := *m.Get()
	if got["a"].(map[string]any)["dsn"] != "shared" || got["b"].(map[string]any)["dsn"] != "shared" {
		t.Fatalf("resolved values = %v", got)
	}

	// The cache does not outlive the reload.
	if err := m.Reload(context.Background(), WithOverride(map[string]any{"c": "enc:third"})); err != nil {
		t.Fatal(err)
	}
	if r.calls != 4 {
		t.Fatalf("resolver calls after reload = %d; want 4", r.calls)
	}
}

func TestSecretMetadataCommitLifecycle(t *testing.T) {
	ctx := context.Background()
	fs := fstest.MapFS{"conf.d/base/a.yaml": {Data: []byte("a: canary\nb: second\n")}}
	var reject bool
	var commits []Committed
	encRes, err := PrefixSecretResolver("enc", "enc:", func(_ context.Context, body string) (string, error) { return body, nil })
	if err != nil {
		t.Fatal(err)
	}
	m, err := New[map[string]string](ctx, WithFS(fs), WithHistory(8), WithProvenance(ProvenanceFull),
		WithSecretResolver(encRes),
		WithValidator(func(*map[string]string) error {
			if reject {
				return errors.New("rejected")
			}
			return nil
		}), WithObserver(observerFunc(func(_ context.Context, e Event) {
			if c, ok := e.(Committed); ok {
				commits = append(commits, c)
			}
		})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	var callbacks int
	Subscribe(m, func(c *map[string]string) *map[string]string { return c }, func(_, _ *map[string]string) { callbacks++ }, WithEqual(func(_, _ *map[string]string) bool { return false }))
	before := m.Snapshot()
	fs["conf.d/base/a.yaml"] = &fstest.MapFile{Data: []byte("a: enc:canary\nb: enc:second\n")}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Proposed.Map()["a"] != "***REDACTED***" || len(plan.Diff) != 0 || m.Snapshot() != before {
		t.Fatal("preview must mask secrets without publishing or inventing a value diff")
	}
	reject = true
	if err := m.Reload(ctx); err == nil || m.Snapshot() != before {
		t.Fatal("failed reload published metadata")
	}
	reject = false
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	masked := m.Snapshot()
	if masked == before || masked.Generation() != before.Generation()+1 || masked.Hash() != before.Hash() {
		t.Fatal("security metadata must publish a new generation with the same value hash")
	}
	if callbacks != 0 || len(commits) != 2 || len(commits[1].Diff()) != 0 || m.History().List()[0] != before {
		t.Fatal("metadata commit must update history/audit without invoking value subscribers")
	}
	if before.Map()["a"] != "canary" || masked.Unredacted().Map()["a"] != "canary" {
		t.Fatal("snapshot payload was mutated")
	}
	data, err := masked.Dump(JSON)
	if err != nil || strings.Contains(string(data), "canary") {
		t.Fatalf("dump leaked a secret: %s (%v)", data, err)
	}
	for _, origin := range masked.Explain("a") {
		if origin.Value != nil && origin.Value != "***REDACTED***" {
			t.Fatalf("unmasked origin: %+v", origin)
		}
	}
	for range 20 {
		if err := m.Reload(ctx); err != nil {
			t.Fatal(err)
		}
		if m.Snapshot() != masked {
			t.Fatal("map iteration order created a spurious metadata commit")
		}
	}
	fs["conf.d/base/a.yaml"] = &fstest.MapFile{Data: []byte("a: canary\nb: second\n")}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot().Map()["a"] != "canary" || callbacks != 0 {
		t.Fatal("metadata removal did not preserve value subscriber semantics")
	}
	if err := m.History().Rollback(context.Background(), masked); err != nil {
		t.Fatal(err)
	}
	rolled := m.Snapshot()
	if rolled.Map()["a"] != "***REDACTED***" {
		t.Fatal("rollback lost resolved paths")
	}
	fs["conf.d/base/a.yaml"] = &fstest.MapFile{Data: []byte("a: enc:canary\nb: enc:second\n")}
	if err := m.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot() != rolled {
		t.Fatal("rollback failed to retain metadata identity")
	}
}

func TestSecretRefCacheSeparatesResolversAndPreservesEveryPath(t *testing.T) {
	// Both prefixes yield the same SecretRef. They still have independent
	// resolution, while repeated references on one resolver share work.
	var calls [2]int
	resolver := func(i int, prefix string) SecretResolver {
		r, err := PrefixSecretResolver("same", prefix, func(context.Context, string) (string, error) { calls[i]++; return "synthetic", nil })
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	ctx := context.Background()
	m, err := New[map[string]string](ctx,
		WithFS(fstest.MapFS{"conf.d/base/a.yaml": {Data: []byte("a: one:x\nb: one:x\nc: two:x\n")}}),
		WithHistory(2), WithSecretResolver(resolver(0, "one:"), resolver(1, "two:")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if calls != [2]int{1, 1} {
		t.Fatalf("resolver calls=%v", calls)
	}
	before := m.Snapshot()
	if err := m.Reload(ctx, WithOverride(map[string]any{"a": "synthetic", "b": "synthetic", "c": "synthetic"})); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot() == before || m.Snapshot().Hash() != before.Hash() {
		t.Fatal("metadata-only change did not publish")
	}
	if err := m.History().Rollback(ctx, before); err != nil {
		t.Fatal(err)
	}
	visible := m.Snapshot().Map()
	for _, key := range []string{"a", "b", "c"} {
		if visible[key] != "***REDACTED***" {
			t.Fatalf("lost redaction at %q", key)
		}
	}
}
