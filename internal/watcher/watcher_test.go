package watcher

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fsnotify/fsnotify"
)

func TestK8sSwapCommit(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   fsnotify.Op
		want bool
	}{
		{"..data", fsnotify.Create, true}, {"..data", fsnotify.Rename, true},
		{"..data_tmp_123", fsnotify.Create, false}, {"..data", fsnotify.Chmod, false},
		{"..data", fsnotify.Remove, false}, {"config.yaml", fsnotify.Create, false},
	} {
		if got := isK8sSwapCommit(tc.op, tc.name); got != tc.want {
			t.Errorf("%s/%v = %v", tc.name, tc.op, got)
		}
	}
}

func TestAddPathWatchesParentOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("x: 1"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := New([]string{path, path, filepath.Join(dir, "missing.yaml")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	watched := w.fsw.WatchList()
	if len(watched) != 1 || watched[0] != dir {
		t.Fatalf("watched = %v", watched)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRelevantEventHiddenPaths(t *testing.T) {
	dir := t.TempDir()
	w := &Watcher{want: map[string]struct{}{
		dir:                        {},
		filepath.Join(dir, ".env"): {},
		filepath.Join(dir, ".settings", "config.yaml"): {},
	}}
	for name, want := range map[string]bool{
		".env": true, ".settings": true, ".env.swp": false, ".unrelated": false,
	} {
		if got := w.relevantEvent(fsnotify.Event{Name: filepath.Join(dir, name), Op: fsnotify.Write}); got != want {
			t.Errorf("relevantEvent(%q) = %t; want %t", name, got, want)
		}
	}
}

func TestTrackReRegistersRecreatedDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "base")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := New([]string{dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	w.track(fsnotify.Event{Name: dir, Op: fsnotify.Remove})
	if got := w.fsw.WatchList(); len(got) != 1 || got[0] != root {
		t.Fatalf("after remove, watched = %v, want ancestor %s", got, root)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w.track(fsnotify.Event{Name: dir, Op: fsnotify.Create})
	if _, ok := w.dirs[dir]; !ok {
		t.Fatalf("recreated dir not re-registered: %v", w.fsw.WatchList())
	}
}

func TestProjectedTargetTracking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("projected-volume symlink replacement requires Unix semantics")
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "..data")
	swap := func(target string) {
		t.Helper()
		staged := link + "_tmp"
		if err := os.Symlink(target, staged); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(staged, link); err != nil {
			t.Fatal(err)
		}
	}
	swap("data-1")
	w := &Watcher{dirs: map[string]struct{}{dir: {}}, projected: make(map[string]string)}
	w.rememberProjectedLocked(dir)
	if got := w.projectedChanges(); len(got) != 0 {
		t.Fatalf("initial target should not trigger reload: %v", got)
	}
	swap("data-2")
	if got := w.projectedChanges(); len(got) != 1 || got[0] != dir {
		t.Fatalf("missed swap without fsnotify event: %v", got)
	}
	if got := w.projectedChanges(); len(got) != 0 {
		t.Fatalf("same target triggered twice: %v", got)
	}
	swap("data-3")
	w.rememberProjectedLocked(dir) // Native swap notification already handled.
	if got := w.projectedChanges(); len(got) != 0 {
		t.Fatalf("native swap should not be re-emitted: %v", got)
	}
}
