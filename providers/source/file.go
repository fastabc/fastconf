package source

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/support"
)

// File reads a single auxiliary file (yaml/json/toml/ini/...) at load time and decodes it by
// extension. Change detection is handled by the manager's shared file watcher
// (Describe().WatchPaths); File does not implement contracts.Watcher.
type File struct {
	path         string
	priority     int
	maxBodyBytes int64
}

// NewFile constructs a File. Default priority is contracts.PriorityStatic, so env and CLI
// providers override it. Override via WithPriority.
func NewFile(path string) *File {
	return &File{path: path, priority: contracts.PriorityStatic, maxBodyBytes: contracts.DefaultMaxBodyBytes}
}

// WithPriority overrides the default priority.
func (f *File) WithPriority(p int) *File { f.priority = p; return f }

// WithMaxBodyBytes limits the file payload before it is decoded. Zero restores the 4 MiB default.
func (f *File) WithMaxBodyBytes(n int64) *File { f.maxBodyBytes = n; return f }

// Name implements contracts.Provider. Returns "file:<path>".
func (f *File) Name() string { return "file:" + f.path }

// Describe implements contracts.Describer. The manager's shared file watcher observes the parent
// directory so atomic symlink swaps are covered.
func (f *File) Describe() contracts.ProviderInfo {
	return contracts.ProviderInfo{Priority: f.priority, WatchPaths: []string{f.path}}
}

// Load implements contracts.Provider. A missing file is an empty layer.
func (f *File) Load(ctx context.Context) (contracts.Snapshot, error) {
	data, ct, rev, err := f.read(ctx)
	return snapshotFrom(f.Name(), data, ct, rev, err)
}

// read returns the raw file, its extension as content-type hint and a stat-based revision. A
// missing file is reported as an empty payload + empty rev (and no error) so the layer can be
// optional. Any other I/O error is propagated.
func (f *File) read(_ context.Context) ([]byte, string, string, error) {
	file, err := os.Open(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, contentTypeForPath(f.path), "", nil
		}
		return nil, "", "", fmt.Errorf("file source: %w", err)
	}
	defer func() { _ = file.Close() }()
	st, err := file.Stat()
	if err != nil {
		return nil, contentTypeForPath(f.path), "", fmt.Errorf("file source: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, contentTypeForPath(f.path), "", fmt.Errorf("file source: %s is not a regular file", f.path)
	}
	data, err := support.ReadAllMax(file, f.maxBodyBytes)
	if err != nil {
		return nil, contentTypeForPath(f.path), "", fmt.Errorf("file source: %w", err)
	}
	rev := strconv.FormatInt(st.ModTime().UnixNano(), 10) + ":" + strconv.FormatInt(st.Size(), 10)
	return data, contentTypeForPath(f.path), rev, nil
}

func contentTypeForPath(p string) string {
	ext := filepath.Ext(p)
	if ext == "" {
		return ""
	}
	return ext // ".yaml" / ".json" / ...
}
