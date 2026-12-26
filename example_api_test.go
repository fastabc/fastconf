package fastconf_test

import (
	"context"
	"errors"
	"fmt"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/source"
)

// ExampleWithApplier_push activates a listener configuration before publication.
func ExampleWithApplier_push() {
	type config struct {
		Port int `json:"port" fc:"min=1,max=65535"`
	}
	ctx := context.Background()
	push := source.NewPush("mesh", "json", []byte(`{"port":8080}`))
	var active int
	mgr, err := fastconf.New[config](ctx, fastconf.WithoutDirDiscovery(), fastconf.WithProvider(push),
		fastconf.WithUnknownFields(fastconf.UnknownError),
		fastconf.WithApplier(func(ctx context.Context, prev, next *config, meta fastconf.ApplyInfo) error {
			// Stand in for binding a new listener before switching traffic.
			if next.Port == 9090 {
				return errors.New("port in use")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			active = next.Port
			return nil
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	for _, port := range []int{9090, 8081} {
		rev := fmt.Sprint("port-", port)
		err := push.Apply(ctx, "json", fmt.Appendf(nil, `{"port":%d}`, port), rev,
			func(ctx context.Context, commit func()) error {
				return mgr.Reload(ctx, fastconf.WithReason("push"), fastconf.WithAfterReload(commit))
			})
		fmt.Println(errors.Is(err, fastconf.ErrApply), active, mgr.Get().Port, mgr.Snapshot().Generation())
	}
	// Output:
	// true 8080 8080 1
	// false 8081 8081 2
}

type apiExampleConfig struct {
	Server struct {
		Addr string `json:"addr" yaml:"addr"`
	} `json:"server" yaml:"server"`
}

// ExampleNew demonstrates the shortest typed entry path: construct a manager,
// read the live value, and close it when the owner shuts down.
func ExampleNew() {
	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(fstest.MapFS{
			"conf.d/base/00-app.yaml": &fstest.MapFile{
				Data: []byte("server:\n  addr: \":8080\"\n"),
			},
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	fmt.Println(mgr.Get().Server.Addr)
	// Output:
	// :8080
}

// ExampleSubscribe demonstrates reacting to a typed subtree after a successful
// commit. Subscribe compares extracted values and fires only when they change.
func ExampleSubscribe() {
	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(fstest.MapFS{
			"conf.d/base/00-app.yaml": &fstest.MapFile{
				Data: []byte("server:\n  addr: \":8080\"\n"),
			},
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	cancel := fastconf.Subscribe(mgr,
		func(c *apiExampleConfig) *string { return &c.Server.Addr },
		func(old, next *string) {
			fmt.Printf("%s -> %s\n", *old, *next)
		},
	)
	defer cancel()

	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{
		"server": map[string]any{"addr": ":9090"},
	})); err != nil {
		fmt.Println(err)
		return
	}
	// Output:
	// :8080 -> :9090
}

// ExampleManager_Errors demonstrates the asynchronous failure stream that lets
// services centralize reload error handling without blocking the writer.
func ExampleManager_Errors() {
	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(fstest.MapFS{
			"conf.d/base/00-app.yaml": &fstest.MapFile{
				Data: []byte("server:\n  addr: \":8080\"\n"),
			},
		}),
		fastconf.WithValidator(func(c *apiExampleConfig) error {
			if c.Server.Addr == "" {
				return fmt.Errorf("server.addr is required")
			}
			return nil
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	if err := mgr.Reload(context.Background(), fastconf.WithOverride(map[string]any{
		"server": map[string]any{"addr": ""},
	})); err == nil {
		fmt.Println("expected validation failure")
		return
	}
	re := <-mgr.Errors()
	fmt.Println(re.Reason, re.Err != nil)
	// Output:
	// override true
}

// ExampleManager_Plan demonstrates previewing a file-backed change before it
// becomes the live snapshot.
func ExampleManager_Plan() {
	files := fstest.MapFS{
		"conf.d/base/00-app.yaml": &fstest.MapFile{Data: []byte("server: {addr: ':8080'}\n")},
	}

	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(files),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	files["conf.d/base/00-app.yaml"].Data = []byte("server: {addr: ':9090'}\n")
	plan, err := mgr.Plan(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := plan.Err(); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(plan.Diff), plan.Proposed.Value().Server.Addr, mgr.Get().Server.Addr)
	// Output:
	// 1 :9090 :8080
}

// ExampleHistory_Rollback demonstrates recovering a retained prior snapshot
// without rerunning the reload pipeline.
func ExampleHistory_Rollback() {
	files := fstest.MapFS{
		"conf.d/base/00-app.yaml": &fstest.MapFile{Data: []byte("server: {addr: ':8080'}\n")},
	}

	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(files),
		fastconf.WithHistory(2),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	files["conf.d/base/00-app.yaml"].Data = []byte("server: {addr: ':9090'}\n")
	if err := mgr.Reload(context.Background()); err != nil {
		fmt.Println(err)
		return
	}
	liveAfterReload := mgr.Get().Server.Addr
	history := mgr.History().List()
	if err := mgr.History().Rollback(context.Background(), history[0]); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(liveAfterReload, mgr.Get().Server.Addr)
	// Output:
	// :9090 :8080
}

// ExampleHistory_Rollback_timeout bounds the wait for the writer, which can be
// busy with an earlier reload during an incident.
func ExampleHistory_Rollback_timeout() {
	files := fstest.MapFS{
		"conf.d/base/00-app.yaml": &fstest.MapFile{Data: []byte("server: {addr: ':8080'}\n")},
	}
	mgr, err := fastconf.New[apiExampleConfig](context.Background(),
		fastconf.WithFS(files),
		fastconf.WithHistory(2),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	files["conf.d/base/00-app.yaml"].Data = []byte("server: {addr: ':9090'}\n")
	if err := mgr.Reload(context.Background()); err != nil {
		fmt.Println(err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	history := mgr.History().List()
	if err := mgr.History().Rollback(ctx, history[0]); err != nil {
		fmt.Println(err) // context.DeadlineExceeded if the writer stayed busy.
		return
	}
	fmt.Println(mgr.Get().Server.Addr)
	// Output:
	// :8080
}

// ExampleLoad_profiles demonstrates a one-shot load with a profile overlay.
func ExampleLoad_profiles() {
	type Config struct {
		Server struct {
			Addr string `json:"addr"`
		} `json:"server"`
		Database struct {
			Pool int `json:"pool"`
		} `json:"database"`
	}
	state, err := fastconf.Load[Config](context.Background(),
		fastconf.WithFS(fstest.MapFS{
			"conf.d/base/00-app.yaml": &fstest.MapFile{
				Data: []byte("server: {addr: ':8080'}\ndatabase: {pool: 10}\n"),
			},
			"conf.d/overlays/prod/10-app.yaml": &fstest.MapFile{
				Data: []byte("server: {addr: ':8443'}\ndatabase: {pool: 32}\n"),
			},
		}),
		fastconf.WithProfile(fastconf.Profile{Names: []string{"prod"}}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	app := state.Value()
	fmt.Println(app.Server.Addr, app.Database.Pool, len(state.Sources()))
	// Output:
	// :8443 32 2
}

type externalSourceExampleConfig struct {
	Server struct {
		Addr string `yaml:"addr" json:"addr"`
	} `yaml:"server" json:"server"`
	Feature struct {
		BetaEnabled bool `yaml:"betaEnabled" json:"betaEnabled"`
	} `yaml:"feature" json:"feature"`
}

// staticExampleProvider contributes an immutable structured map. Byte documents
// use providers/source, which decodes them before returning a snapshot.
type staticExampleProvider struct {
	name     string
	priority int
	data     map[string]any
}

func (p *staticExampleProvider) Name() string { return p.name }
func (p *staticExampleProvider) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: p.priority}
}

func (p *staticExampleProvider) Load(context.Context) (contracts.Snapshot, error) {
	// The provider owns this map; FastConf copies it before merging.
	return contracts.Snapshot{Map: p.data}, nil
}

// ExampleWithProvider combines an inline YAML document with an already-structured
// provider. Higher provider priorities override lower ones.
func ExampleWithProvider() {
	demo := &staticExampleProvider{
		name:     "demo-static",
		priority: contracts.PriorityKV,
		data: map[string]any{
			"server":  map[string]any{"addr": ":9090"},
			"feature": map[string]any{"betaEnabled": true},
		},
	}

	// Inline documents default to PriorityStatic (10), below PriorityKV (30).
	seed := source.NewBytes("seed", "yaml",
		[]byte("server:\n  addr: \":8080\"\nfeature:\n  betaEnabled: false\n"),
	)

	mgr, err := fastconf.New[externalSourceExampleConfig](context.Background(),
		fastconf.WithFS(fstest.MapFS{}), // this example uses only providers
		fastconf.WithProvider(seed, demo),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = mgr.Close() }()

	app := mgr.Get()
	fmt.Printf("%s %t\n", app.Server.Addr, app.Feature.BetaEnabled)
	// Output:
	// :9090 true
}

func ExampleLoad_tagDefaults() {
	type Config struct {
		Port    int           `json:"port" default:"8080"`
		Timeout time.Duration `json:"timeout" default:"5s"`
		Enabled bool          `json:"enabled" default:"true"`
		Hosts   []string      `json:"hosts" default:"a,b"`
	}
	st, err := fastconf.Load[Config](context.Background(), fastconf.WithFS(fstest.MapFS{
		"conf.d/base/app.yaml": {Data: []byte("enabled: false\n")},
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	c := st.Value()
	fmt.Printf("port=%d timeout=%s enabled=%t hosts=%v\n", c.Port, c.Timeout, c.Enabled, c.Hosts)
	// Output:
	// port=8080 timeout=5s enabled=false hosts=[a b]
}

func ExampleSubscribe_subtree() {
	type LogConfig struct {
		Level string `json:"level"`
	}
	type DBConfig struct {
		DSN  string `json:"dsn"`
		Pool int    `json:"pool"`
	}
	type Config struct {
		Log      LogConfig `json:"log"`
		Database DBConfig  `json:"database"`
	}
	m, err := fastconf.New[Config](context.Background(), fastconf.WithFS(fstest.MapFS{
		"conf.d/base/app.yaml": {Data: []byte("log: {level: info}\ndatabase: {dsn: 'pg://a', pool: 5}\n")},
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = m.Close() }()
	defer fastconf.Subscribe(m, func(c *Config) *LogConfig { return &c.Log }, func(old, next *LogConfig) { fmt.Printf("log: %s -> %s\n", old.Level, next.Level) })()
	defer fastconf.Subscribe(m, func(c *Config) *DBConfig { return &c.Database }, func(old, next *DBConfig) { fmt.Printf("db: %s -> %s\n", old.DSN, next.DSN) })()
	if err := m.Reload(context.Background(), fastconf.WithOverride(map[string]any{"log": map[string]any{"level": "debug"}})); err != nil {
		fmt.Println(err)
	}
	// Output:
	// log: info -> debug
}
