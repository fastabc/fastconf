package confmap_test

import (
	"fmt"
	"testing"

	"github.com/fastabc/fastconf/confmap"
)

// Keep the historical benchmark name for comparable measurements.
func BenchmarkDeep_Wide(b *testing.B) {
	for _, strict := range []bool{false, true} {
		b.Run(fmt.Sprintf("Strict=%t", strict), func(b *testing.B) {
			dst, src := map[string]any{}, map[string]any{}
			for i := range 100 {
				a, z := map[string]any{}, map[string]any{}
				for j := range 100 {
					key := fmt.Sprintf("key%03d", j)
					a[key], z[key] = 0, j
				}
				section := fmt.Sprintf("section%03d", i)
				dst[section], src[section] = a, z
			}
			// Keep all paths overlapping on every iteration.
			opt := confmap.Options{Strict: strict}
			b.ReportAllocs()
			for b.Loop() {
				if err := confmap.MergeInPlace(dst, src, opt); err != nil {
					b.Fatal(err)
				}
			}
			if dst["section099"].(map[string]any)["key099"] != 99 {
				b.Fatal("overlay not applied")
			}
		})
	}
}
