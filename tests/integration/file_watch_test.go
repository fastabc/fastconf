package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/dotenv"
	k8s "github.com/fastabc/fastconf/providers/k8s"
	"github.com/fastabc/fastconf/providers/source"
)

type slowFileWatchProvider struct{ loads atomic.Int64 }

func (*slowFileWatchProvider) Name() string { return "slow-file-watch" }

func (p *slowFileWatchProvider) Load(ctx context.Context) (contracts.Snapshot, error) {
	p.loads.Add(1)
	select {
	case <-time.After(100 * time.Millisecond):
		return contracts.Snapshot{Map: map[string]any{}}, nil
	case <-ctx.Done():
		return contracts.Snapshot{}, ctx.Err()
	}
}

func TestFileWatch_ChurnDoesNotBuildBacklog(t *testing.T) {
	conf := t.TempDir()
	path := filepath.Join(conf, "base", "a.yaml")
	writeFile(t, path, "v: initial\n")
	p := &slowFileWatchProvider{}
	mgr, err := fastconf.New[map[string]string](context.Background(), fastconf.WithDir(conf),
		fastconf.WithProvider(p), fastconf.WithWatch(fastconf.Watch{
			Quiet: 5 * time.Millisecond, MaxLag: 20 * time.Millisecond,
		}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	writeFile(t, path, "v: changing\n")
	// Load 1 is construction. Wait for the watcher to start load 2 before
	// building up file events and placing a manual reload behind them.
	waitFor(t, func() bool { return p.loads.Load() >= 2 }, "first file-triggered reload")
	churn := func(writes int) {
		for range writes {
			writeFile(t, path, "v: changing\n")
			time.Sleep(10 * time.Millisecond)
		}
	}
	churn(60)
	manual := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		manual <- mgr.Reload(ctx)
	}()
	churn(40)
	stoppedAt := p.loads.Load()
	writeFile(t, path, "v: last\n")
	if err := await(t, manual); err != nil {
		t.Errorf("manual reload starved during file churn: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if delta := p.loads.Load() - stoppedAt; delta > 2 {
		t.Errorf("file reload backlog: %d loads after writes stopped, want <= 2", delta)
	}
	waitFor(t, func() bool { return (*mgr.Get())["v"] == "last" }, "last file change")
}

// A provider can explicitly opt a dotfile into native file watching.
func TestWatcher_ExplicitDotEnvFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".env")
	writeFile(t, path, "APP_NAME=first\n")
	provider := dotenv.New("APP_", path).WithLookup(func(string) (string, bool) { return "", false })
	mgr, err := fastconf.New[map[string]string](t.Context(),
		fastconf.WithDir(t.TempDir()), fastconf.WithProvider(provider), fastconf.WithWatch(fastconf.Watch{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if got := (*mgr.Get())["name"]; got != "first" {
		t.Fatalf("initial dotenv name = %q", got)
	}
	writeFile(t, path, "APP_NAME=second\n")
	waitFor(t, func() bool { return (*mgr.Get())["name"] == "second" }, "updated explicit .env")
}

func TestWatcher_HotReloadOnFileChange(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-app.yaml"), `
server:
  addr: ":8080"
`)
	writeFile(t, filepath.Join(conf, "base", "20-database.yaml"), `
database:
  dsn: postgres://v1
  pool: 1
`)
	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	if mgr.Get().Database.DSN != "postgres://v1" {
		t.Fatalf("initial dsn: %q", mgr.Get().Database.DSN)
	}

	gen1 := mgr.Snapshot().Generation()

	writeFile(t, filepath.Join(conf, "base", "20-database.yaml"), `
database:
  dsn: postgres://v2-hot
  pool: 99
`)

	waitFor(t, func() bool { return mgr.Get().Database.DSN == "postgres://v2-hot" }, "hot reload")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance")
	}
}

// TestWatcher_SurvivesInitContextCancel verifies that the ctx passed to New
// bounds initialisation only. Canceling it afterwards must not stop the
// background file watcher.
func TestWatcher_SurvivesInitContextCancel(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00.yaml"), "database:\n  dsn: v1\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	mgr, err := fastconf.New[appCfg](ctx,
		fastconf.WithDir(conf),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	writeFile(t, filepath.Join(conf, "base", "00.yaml"), "database:\n  dsn: v2\n")
	waitFor(t, func() bool { return mgr.Get().Database.DSN == "v2" }, "hot reload after init ctx cancel")
}

func TestWatcher_FailedReloadKeepsState(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "20-database.yaml"), `
database:
  dsn: ok
  pool: 1
`)
	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
		fastconf.WithStrictMerge(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	gen1 := mgr.Snapshot().Generation()

	writeFile(t, filepath.Join(conf, "base", "20-database.yaml"), "::: invalid yaml: [")
	if event := await(t, mgr.Errors()); event.Err == nil {
		t.Fatal("watcher published no reload failure")
	}

	if mgr.Snapshot().Generation() != gen1 {
		t.Errorf("generation must not advance on failed reload")
	}
	if mgr.Get().Database.DSN != "ok" {
		t.Errorf("old state lost: %q", mgr.Get().Database.DSN)
	}
}

// TestWatcher_HotReloadOnOverlayProfileChange verifies that modifying a file
// inside a profile-specific overlay directory (overlays/<profile>/) triggers a
// hot-reload. Regression: an earlier watcher only watched the static
// overlays/ root and missed the profile sub-directory entirely.
func TestWatcher_HotReloadOnOverlayProfileChange(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-app.yaml"), "server:\n  addr: \":8080\"\n")
	writeFile(t, filepath.Join(conf, "overlays", "production", "10-prod.yaml"),
		"database:\n  dsn: postgres://prod-v1\n  pool: 5\n")

	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithProfile(fastconf.Profile{Names: []string{"production"}}),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	if mgr.Get().Database.DSN != "postgres://prod-v1" {
		t.Fatalf("initial dsn: %q", mgr.Get().Database.DSN)
	}
	gen1 := mgr.Snapshot().Generation()

	// Modify the profile-specific overlay file.
	writeFile(t, filepath.Join(conf, "overlays", "production", "10-prod.yaml"),
		"database:\n  dsn: postgres://prod-v2\n  pool: 10\n")

	waitFor(t, func() bool { return mgr.Get().Database.DSN == "postgres://prod-v2" },
		"hot reload on profile overlay change")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance after profile overlay change")
	}
}

func TestWatcher_AddsNewOverlayDirAfterReload(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-app.yaml"), "server:\n  addr: \":8080\"\n")
	if err := os.MkdirAll(filepath.Join(conf, "overlays"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithProfile(fastconf.Profile{Names: []string{"production"}}),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	writeFile(t, filepath.Join(conf, "overlays", "production", "10-prod.yaml"),
		"database:\n  dsn: postgres://prod-v1\n  pool: 5\n")
	if err := mgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().Database.DSN; got != "postgres://prod-v1" {
		t.Fatalf("after manual reload dsn: got %q", got)
	}
	gen1 := mgr.Snapshot().Generation()

	writeFile(t, filepath.Join(conf, "overlays", "production", "10-prod.yaml"),
		"database:\n  dsn: postgres://prod-v2\n  pool: 10\n")

	waitFor(t, func() bool { return mgr.Get().Database.DSN == "postgres://prod-v2" },
		"hot reload after dynamic overlay dir registration")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance after dynamic overlay dir change")
	}
}

func TestWatcher_AddsNewAxisDirAfterReload(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-app.yaml"), "server:\n  addr: \":8080\"\n")
	if err := os.MkdirAll(filepath.Join(conf, "regions"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FASTCONF_TEST_REGION", "eu")

	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithAxes(
			fastconf.Axis{Dir: "regions", Env: "FASTCONF_TEST_REGION", Priority: 0},
		),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	writeFile(t, filepath.Join(conf, "regions", "eu", "10-region.yaml"),
		"database:\n  dsn: postgres://eu-v1\n  pool: 2\n")
	if err := mgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Get().Database.DSN; got != "postgres://eu-v1" {
		t.Fatalf("after manual reload dsn: got %q", got)
	}
	gen1 := mgr.Snapshot().Generation()

	writeFile(t, filepath.Join(conf, "regions", "eu", "10-region.yaml"),
		"database:\n  dsn: postgres://eu-v2\n  pool: 20\n")

	waitFor(t, func() bool { return mgr.Get().Database.DSN == "postgres://eu-v2" },
		"hot reload after dynamic axis dir registration")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance after dynamic axis dir change")
	}
}

// TestWatcher_HotReloadOnHierarchicalAxisChange verifies hot-reload fires when
// a multi-axis overlay file changes — axis dirs must be watched too.
func TestWatcher_HotReloadOnHierarchicalAxisChange(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-app.yaml"), "server:\n  addr: \":8080\"\n")
	// Axis overlay directory: conf.d/regions/eu/10-region.yaml
	writeFile(t, filepath.Join(conf, "regions", "eu", "10-region.yaml"),
		"database:\n  dsn: postgres://eu-v1\n  pool: 2\n")

	t.Setenv("FASTCONF_TEST_REGION", "eu")

	mgr, err := fastconf.New[appCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithAxes(
			fastconf.Axis{Dir: "regions", Env: "FASTCONF_TEST_REGION", Priority: 0},
		),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	if mgr.Get().Database.DSN != "postgres://eu-v1" {
		t.Fatalf("initial dsn: %q", mgr.Get().Database.DSN)
	}
	gen1 := mgr.Snapshot().Generation()

	// Modify the axis-specific overlay file.
	writeFile(t, filepath.Join(conf, "regions", "eu", "10-region.yaml"),
		"database:\n  dsn: postgres://eu-v2\n  pool: 20\n")

	waitFor(t, func() bool { return mgr.Get().Database.DSN == "postgres://eu-v2" },
		"hot reload on hierarchical axis overlay change")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance after axis overlay change")
	}
}

type downwardWatchCfg struct {
	Labels map[string]string `json:"labels" yaml:"labels"`
}

// TestWatch_DownwardAPIAtomicSwapTriggersReload verifies that a provider which
// exposes projected-volume leaf paths participates in the shared K8s-aware
// filesystem watcher. The symlink layout mirrors a mounted Downward API
// volume: labels -> ..data/labels, with ..data atomically retargeted.
func TestWatch_DownwardAPIAtomicSwapTriggersReload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Kubernetes projected-volume symlink replacement requires Unix rename semantics")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-seed.yaml"), "seed: true\n")

	podinfo := filepath.Join(dir, "podinfo")
	if err := os.MkdirAll(filepath.Join(podinfo, "data-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(podinfo, "data-v1", "labels"), "app=\"v1\"\n")
	if err := os.Symlink("data-v1", filepath.Join(podinfo, "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "labels"), filepath.Join(podinfo, "labels")); err != nil {
		t.Fatal(err)
	}

	mgr, err := fastconf.New[downwardWatchCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithProvider(k8s.New(k8s.Options{
			LabelsPath: filepath.Join(podinfo, "labels"),
		})),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	if got := mgr.Get().Labels["app"]; got != "v1" {
		t.Fatalf("initial label app = %q want v1", got)
	}
	gen1 := mgr.Snapshot().Generation()

	if err := os.MkdirAll(filepath.Join(podinfo, "data-v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(podinfo, "data-v2", "labels"), "app=\"v2\"\n")
	tmpLink := filepath.Join(podinfo, "..data_tmp_swap")
	if err := os.Symlink("data-v2", tmpLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpLink, filepath.Join(podinfo, "..data")); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool { return mgr.Get().Labels["app"] == "v2" }, "downward API reload after ..data swap")
	if mgr.Snapshot().Generation() == gen1 {
		t.Errorf("generation did not advance after downward API swap")
	}
}

func TestWatch_BoundFileAtomicReplaceTriggersReload(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00-seed.yaml"), "{}\n")
	path := filepath.Join(t.TempDir(), "external config.yaml")
	writeFile(t, path, "value: initial\n")
	type config struct {
		Value string `json:"value"`
	}
	mgr, err := fastconf.New[config](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithProvider(source.NewFile(path)),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if got := mgr.Get().Value; got != "initial" {
		t.Fatalf("initial value = %q", got)
	}

	// A second replacement proves the watch survives replacing the original file.
	for _, want := range []string{"second", "third"} {
		before := mgr.Snapshot().Generation()
		tmp := path + ".tmp"
		writeFile(t, tmp, "value: "+want+"\n")
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return mgr.Get().Value == want }, "bound file replacement: "+want)
		if mgr.Snapshot().Generation() <= before {
			t.Fatal("replacement did not publish a new generation")
		}
	}
}

type vCfg struct {
	V int `json:"v"`
}

// A new overlay whose value equals the current config does not publish, but
// its directory must still be watched.
func TestWatcher_WatchesNewSourceWithUnchangedValue(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00.yaml"), "v: 1\n")
	mgr, err := fastconf.New[vCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithProfile(fastconf.Profile{Names: []string{"prod"}}),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	gen := mgr.Snapshot().Generation()
	overlay := filepath.Join(conf, "overlays", "prod", "a.yaml")
	writeFile(t, overlay, "v: 1\n")
	if err := mgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mgr.Snapshot().Generation() != gen {
		t.Fatalf("identical value should not publish")
	}
	writeFile(t, overlay, "v: 2\n")
	waitFor(t, func() bool { return mgr.Get().V == 2 }, "hot reload of overlay added with unchanged value")
}

// Removing and recreating a watched directory must re-register it.
func TestWatcher_RecreatedDirIsWatchedAgain(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "conf.d")
	base := filepath.Join(conf, "base")
	writeFile(t, filepath.Join(base, "00.yaml"), "v: 1\n")
	mgr, err := fastconf.New[vCfg](context.Background(),
		fastconf.WithDir(conf),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	if event := await(t, mgr.Errors()); !errors.Is(event.Err, fastconf.ErrNoSources) {
		t.Fatalf("removed base reload = %v; want ErrNoSources", event.Err)
	}
	writeFile(t, filepath.Join(base, "00.yaml"), "v: 2\n")
	waitFor(t, func() bool { return mgr.Get().V == 2 }, "reload after base dir recreation")
	writeFile(t, filepath.Join(base, "00.yaml"), "v: 3\n")
	waitFor(t, func() bool { return mgr.Get().V == 3 }, "edit inside recreated base dir")
}

// Creating a profile under a custom overlay parent must reload without a manual Reload.
func TestWatcher_CustomOverlayParent(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "conf.d")
	writeFile(t, filepath.Join(conf, "base", "00.yaml"), "v: 1\n")
	writeFile(t, filepath.Join(conf, "_meta.yaml"), "spec:\n  overlayDir: custom\n")
	if err := os.MkdirAll(filepath.Join(conf, "custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	mgr, err := fastconf.New[vCfg](context.Background(), fastconf.WithDir(conf),
		fastconf.WithProfile(fastconf.Profile{Names: []string{"prod"}}),
		fastconf.WithWatch(fastconf.Watch{Quiet: 20 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	for i, parent := range []string{"custom", "other"} {
		if i > 0 {
			if err := os.MkdirAll(filepath.Join(conf, parent), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(conf, "_meta.yaml"), "spec:\n  overlayDir: "+parent+"\n")
			waitFor(t, func() bool { return mgr.Get().V == 1 }, "updated overlay metadata")
		}
		overlay := filepath.Join(conf, parent, "prod", "00.yaml")
		writeFile(t, overlay, "v: 2\n")
		waitFor(t, func() bool { return mgr.Get().V == 2 }, "new custom overlay")
		writeFile(t, overlay, "v: 3\n")
		waitFor(t, func() bool { return mgr.Get().V == 3 }, "custom overlay edit")
	}
}
