package source_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/source"
)

func TestSource_LoadRejectsOversizedDocuments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.yaml")
	if err := os.WriteFile(path, []byte("a: 12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []contracts.Provider{
		source.NewBytes("large", "yaml", []byte("a: 12345")).WithMaxBodyBytes(4),
		source.NewFile(path).WithMaxBodyBytes(4),
	} {
		t.Run(p.Name(), func(t *testing.T) {
			_, err := p.Load(context.Background())
			if !errors.Is(err, contracts.ErrTooLarge) || !errors.Is(err, fastconf.ErrTooLarge) {
				t.Fatalf("Load error = %v; want both public ErrTooLarge sentinels", err)
			}
		})
	}
}

func TestSource_DecodesByContentType(t *testing.T) {
	snap, err := source.NewBytes("inline", ".yaml", []byte("a: 1\nb: two\n")).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Map["a"] != 1 || snap.Map["b"] != "two" {
		t.Errorf("decoded %v", snap.Map)
	}
	if snap.Revision == "" {
		t.Error("bytes source must carry a content revision")
	}
}

func TestSource_UnknownContentTypeNamesSource(t *testing.T) {
	_, err := source.NewBytes("inline", "application/no-such-format", []byte("garbage")).Load(context.Background())
	if !errors.Is(err, codec.ErrUnknownCodec) {
		t.Fatalf("want ErrUnknownCodec, got %v", err)
	}
	if !strings.Contains(err.Error(), "inline") {
		t.Errorf("error missing source name: %v", err)
	}
}

func TestSource_EmptyPayloadIsEmptyLayer(t *testing.T) {
	snap, err := source.NewBytes("empty", "", nil).Load(context.Background())
	if err != nil || len(snap.Map) != 0 {
		t.Fatalf("Load = %v, %v; want empty map", snap.Map, err)
	}
}

func TestSource_DescribeCarriesPriorityAndWatchPaths(t *testing.T) {
	b := source.NewBytes("seed", ".yaml", []byte("a: 1")).WithPriority(contracts.PriorityKV)
	if got := contracts.Describe(b).Priority; got != contracts.PriorityKV {
		t.Errorf("bytes priority = %d", got)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := source.NewFile(path)
	info := contracts.Describe(f)
	if len(info.WatchPaths) != 1 || info.WatchPaths[0] != path {
		t.Fatalf("file WatchPaths = %v", info.WatchPaths)
	}
	snap, err := f.Load(context.Background())
	if err != nil || snap.Revision == "" || snap.Map["a"] != 1 {
		t.Fatalf("file Load = %#v, %v", snap, err)
	}
}

func TestLiteralFileExtensionsAndMIMEHints(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	codec.RegisterExt("custom;explicit", "json")
	for _, tc := range []struct {
		file    string
		unknown bool
	}{{"input.json;draft", true}, {"input.CUSTOM;EXPLICIT", false}, {"input.JSON", false}} {
		t.Run(tc.file, func(t *testing.T) {
			full := filepath.Join(dir, tc.file)
			data := []byte(`{"value":"ok"}`)
			if err := os.WriteFile(full, data, 0600); err != nil {
				t.Fatal(err)
			}
			files := os.DirFS(dir)
			for _, p := range []contracts.Provider{source.NewFile(full), source.NewFS(files, tc.file)} {
				snap, err := p.Load(ctx)
				if tc.unknown {
					if !errors.Is(err, codec.ErrUnknownCodec) {
						t.Errorf("%s: want unknown codec, got %v", p.Name(), err)
					}
				} else if err != nil || snap.Map["value"] != "ok" {
					t.Errorf("%s: snapshot=%v error=%v", p.Name(), snap, err)
				}
			}
			for _, virtual := range []bool{false, true} {
				name := full
				var opts []fastconf.Option
				if virtual {
					name = tc.file
					opts = []fastconf.Option{fastconf.WithFS(files)}
				}
				got, err := fastconf.LoadFile[map[string]string](name, opts...)
				if tc.unknown {
					if !errors.Is(err, codec.ErrUnknownCodec) || !errors.Is(err, fastconf.ErrDecode) {
						t.Errorf("LoadFile(%q): want ErrDecode + ErrUnknownCodec, got %v", name, err)
					}
				} else if err != nil || (*got)["value"] != "ok" {
					t.Errorf("LoadFile(%q)=%v, %v", name, got, err)
				}
			}
		})
	}
	snap, err := source.NewBytes("inline", "application/json; charset=utf-8", []byte(`{"value":"ok"}`)).Load(ctx)
	if err != nil || snap.Map["value"] != "ok" {
		t.Fatalf("MIME with parameters: %v, %v", snap, err)
	}
}
