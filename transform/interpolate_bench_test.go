package transform

import (
	"fmt"
	"testing"
)

func BenchmarkInterpolate(b *testing.B) {
	for _, count := range []int{0, 50} {
		b.Run(fmt.Sprintf("1000Keys/%dPlaceholders", count), func(b *testing.B) {
			root := make(map[string]any, 1000)
			var keys []string
			for i := range 1000 {
				k := fmt.Sprintf("key%04d", i)
				root[k] = "static value"
				if i < count {
					keys = append(keys, k)
				}
			}
			expand := Interpolate(InterpolateOptions{Lookup: func(string) (string, bool) { return "localhost", true }})
			b.ReportAllocs()
			for b.Loop() {
				// Restore each token so subsequent iterations still perform real work.
				for _, k := range keys {
					root[k] = "https://${HOST}/"
				}
				if err := expand(root); err != nil {
					b.Fatal(err)
				}
			}
			for _, k := range keys {
				if root[k] != "https://localhost/" {
					b.Fatalf("%s was not expanded", k)
				}
			}
		})
	}
}
