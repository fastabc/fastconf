package fastconf

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf/codec"
)

func TestLoadFileRespectsWithFS(t *testing.T) {
	type cfg struct {
		Host string        `json:"host"`
		TTL  time.Duration `json:"ttl"`
	}
	fsys := fstest.MapFS{
		"app.yaml": {Data: []byte("host: embedded.local\nttl: 15s\n")},
	}
	got, err := LoadFile[cfg]("app.yaml", WithFS(fsys))
	if err != nil {
		t.Fatalf("LoadFile with WithFS failed: %v", err)
	}
	if got.Host != "embedded.local" || got.TTL != 15*time.Second {
		t.Fatalf("got = %+v; want host=embedded.local ttl=15s", got)
	}
}

func TestUserWithTypedHookOverridesBuiltinDurationHook(t *testing.T) {
	type cfg struct {
		Retention time.Duration `json:"retention"`
	}
	daysHook := codec.TypedHookFunc{
		MatchFn: func(target reflect.Type) bool {
			return target == reflect.TypeFor[time.Duration]()
		},
		ConvertFn: func(raw any, _ reflect.Type) (any, error) {
			s, ok := raw.(string)
			if ok && strings.HasSuffix(s, "d") {
				return 7 * 24 * time.Hour, nil
			}
			return raw, nil
		},
	}
	fsys := fstest.MapFS{
		"conf.d/base/00.yaml": {Data: []byte("retention: 7d\n")},
	}
	st, err := Load[cfg](context.Background(), WithFS(fsys), WithTypedHook(daysHook))
	if err != nil {
		t.Fatalf("Load with custom Duration hook failed: %v", err)
	}
	if st.Value().Retention != 7*24*time.Hour {
		t.Fatalf("Retention = %v; want 168h", st.Value().Retention)
	}
}
