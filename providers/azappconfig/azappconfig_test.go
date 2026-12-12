package azappconfig

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	sdk "github.com/Azure/azure-sdk-for-go/sdk/data/azappconfig"
	"github.com/fastabc/fastconf/contracts"
)

type fakeAPI struct {
	pages    [][]sdk.Setting
	err      error
	selector sdk.SettingSelector
}

func (f *fakeAPI) NewListSettingsPager(s sdk.SettingSelector, _ *sdk.ListSettingsOptions) *runtime.Pager[sdk.ListSettingsPageResponse] {
	f.selector = s
	n := 0
	return runtime.NewPager(runtime.PagingHandler[sdk.ListSettingsPageResponse]{
		More: func(sdk.ListSettingsPageResponse) bool { return n < len(f.pages) },
		Fetcher: func(context.Context, *sdk.ListSettingsPageResponse) (sdk.ListSettingsPageResponse, error) {
			if f.err != nil && n > 0 {
				return sdk.ListSettingsPageResponse{}, f.err
			}
			page := f.pages[n]
			n++
			return sdk.ListSettingsPageResponse{Settings: page}, nil
		},
	})
}
func setting(key, label, v string) sdk.Setting {
	return sdk.Setting{Key: &key, Label: &label, Value: &v}
}

func TestProviderRegistrationMetadata(t *testing.T) {
	client := &fakeAPI{}
	p, err := New(Config{Prefix: "app:", Label: "pre prod", Priority: 37}, client)
	if err != nil {
		t.Fatal(err)
	}
	var provider contracts.Provider = p
	if got, want := provider.Name(), "azappconfig:app:?label=pre+prod"; got != want {
		t.Fatalf("Name() = %q; want %q", got, want)
	}
	if got := contracts.Describe(provider).Priority; got != 37 {
		t.Fatalf("priority = %d; want 37", got)
	}
	if client.selector.KeyFilter != nil || client.selector.LabelFilter != nil {
		t.Fatal("metadata lookup called the service")
	}
}

func TestPagesLabelsAndRevision(t *testing.T) {
	f := &fakeAPI{pages: [][]sdk.Setting{{setting("app:server:host", "prod", "one")}, {setting("app:literal.dot", "prod", "true")}}}
	p, err := New(Config{Prefix: "app:", Label: "prod"}, f)
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"server": map[string]any{"host": "one"}, "literal.dot": "true"}
	if !reflect.DeepEqual(first.Map, want) || *f.selector.LabelFilter != "prod" || *f.selector.KeyFilter != "app:*" {
		t.Fatalf("load = %+v, selector=%+v", first, f.selector)
	}
	f.pages[0], f.pages[1] = f.pages[1], f.pages[0]
	second, err := p.Load(context.Background())
	if err != nil || second.Revision != first.Revision {
		t.Fatalf("order affects revision: %v", err)
	}
	f.pages = [][]sdk.Setting{{}}
	empty, err := p.Load(context.Background())
	if err != nil || len(empty.Map) != 0 || empty.Revision == first.Revision {
		t.Fatalf("delete = %+v %v", empty, err)
	}
	p, _ = New(Config{Prefix: "a*,\\"}, f)
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *f.selector.LabelFilter != "\x00" || *f.selector.KeyFilter != `a\*\,\\*` {
		t.Fatalf("literal filter: %+v", f.selector)
	}
}

func TestAtomicFailures(t *testing.T) {
	special := setting("a", "", "secret")
	contentType := "application/vnd.microsoft.appconfig.keyvaultref+json;charset=utf-8"
	special.ContentType = &contentType
	for _, rows := range [][]sdk.Setting{
		{setting("a", "other", "x")}, {setting("a", "", "x"), setting("a:b", "", "y")},
		{setting("a", "", "x"), setting("a", "", "y")}, {setting("a::b", "", "x")}, {special},
	} {
		p, _ := New(Config{}, &fakeAPI{pages: [][]sdk.Setting{rows}})
		if snap, err := p.Load(context.Background()); err == nil || snap.Map != nil {
			t.Fatalf("accepted invalid tree: %+v %v", snap, err)
		}
	}
	denied := errors.New("secret upstream error")
	p, _ := New(Config{}, &fakeAPI{pages: [][]sdk.Setting{{setting("a", "", "x")}, {}}, err: denied})
	if snap, err := p.Load(context.Background()); !errors.Is(err, denied) || snap.Map != nil {
		t.Fatalf("partial page: %+v %v", snap, err)
	}
	p, _ = New(Config{}, &fakeAPI{pages: [][]sdk.Setting{{setting("a", "", "too large")}}}, WithMaxBodyBytes(2))
	if _, err := p.Load(context.Background()); !errors.Is(err, contracts.ErrTooLarge) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestJSONContentTypeValues(t *testing.T) {
	row := setting("app:limits", "prod", `{"rps":10,"burst":"x"}`)
	ct := "application/json; charset=utf-8"
	row.ContentType = &ct
	for _, enabled := range []bool{false, true} {
		var opts []Option
		if enabled {
			opts = append(opts, WithJSONValues())
		}
		p, err := New(Config{Prefix: "app:", Label: "prod"}, &fakeAPI{pages: [][]sdk.Setting{{row}}}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := p.Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var want any = *row.Value
		if enabled {
			want = map[string]any{"rps": json.Number("10"), "burst": "x"}
		}
		if !reflect.DeepEqual(snap.Map["limits"], want) {
			t.Fatalf("%#v", snap.Map)
		}
	}
	for _, bad := range []string{`{"sensitive":`, `{} {}`} {
		row.Value = &bad
		p, _ := New(Config{Prefix: "app:", Label: "prod"}, &fakeAPI{pages: [][]sdk.Setting{{row}}}, WithJSONValues())
		_, err := p.Load(context.Background())
		if err == nil || strings.Contains(err.Error(), bad) {
			t.Fatalf("unsafe error: %v", err)
		}
	}
}

func TestBodyLimitOptionCanBeSharedAcrossConstructors(t *testing.T) {
	opt := WithMaxBodyBytes(-1)
	for i := range 8 {
		t.Run(string(rune('a'+i)), func(t *testing.T) {
			t.Parallel()
			p, err := New(Config{}, &fakeAPI{}, WithMaxBodyBytes(1), opt)
			if err != nil {
				t.Fatal(err)
			}
			if p.maxBytes != contracts.DefaultMaxBodyBytes {
				t.Fatalf("limit=%d", p.maxBytes)
			}
		})
	}
}
