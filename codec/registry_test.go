package codec

import (
	"errors"
	"testing"
)

// Content-type resolution returns the same codec, so HTTP sources
// inherit the rejection.
func TestYAMLContentTypeRejectsMultipleDocuments(t *testing.T) {
	c, _ := ByContentType("application/yaml")
	if _, err := c.Decode([]byte("a: 1\n---\nb: 2\n")); err == nil {
		t.Fatal("yaml Decode: want multi-document error")
	}
}

func TestByContentType(t *testing.T) {
	for _, tc := range []struct {
		input string
		types []string
	}{
		{"a: 1\n", []string{"application/yaml", "application/x-yaml", "text/yaml; charset=utf-8", "yml", ".yaml"}},
		{`{"a":1}`, []string{"application/json", "text/json", "json"}},
	} {
		for _, ct := range tc.types {
			t.Run(ct, func(t *testing.T) {
				c, ok := ByContentType(ct)
				if !ok {
					t.Fatalf("ByContentType(%q) not found", ct)
				}
				if _, err := c.Decode([]byte(tc.input)); err != nil {
					t.Fatalf("decode: %v", err)
				}
			})
		}
	}
	if _, ok := ByContentType("text/html"); ok {
		t.Fatal("text/html must not resolve to a codec")
	}
}

func TestForPath(t *testing.T) {
	for _, tc := range []struct{ name, explicit, key, want string }{
		{"explicit wins", "JSON", "folder/config.yaml", "json"},
		{"infer from key", "", "folder/config.YML", "yaml"},
		{"missing extension", "", "folder/config", ""},
		{"unknown extension", "", "folder/config.unknown", ""},
		{"invalid explicit does not fall back", "unknown", "config.json", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ForPath(tc.explicit, tc.key)
			if tc.want == "" {
				if got != nil || !errors.Is(err, ErrUnknownCodec) {
					t.Fatalf("ForPath = %v, %v; want ErrUnknownCodec", got, err)
				}
				return
			}
			want, _ := For(tc.want)
			if err != nil || got != want {
				t.Fatalf("ForPath = %T, %v; want %T", got, err, want)
			}
		})
	}
}

func TestRegister_NilPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on nil codec registration")
		}
	}()
	Register("nilcodec", nil)
}
