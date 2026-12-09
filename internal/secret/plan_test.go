package secret

import (
	"reflect"
	"testing"
	"time"
)

func TestPlanWithExactPaths(t *testing.T) {
	type C struct {
		Annotations map[string]string `json:"annotations"`
	}
	base := Compile(reflect.TypeFor[C](), nil)
	path := []string{"annotations", "example.com/token"}
	plan := base.WithExactPaths([][]string{path})
	path[1] = "changed"
	tree := map[string]any{"annotations": map[string]any{"example.com/token": "plain", "other": "visible"}}
	plan.Apply(tree, nil)
	a := tree["annotations"].(map[string]any)
	if a["example.com/token"] != "***REDACTED***" || a["other"] != "visible" {
		t.Fatal(a)
	}
	if !plan.PatternsMatch("annotations.example.com/token", "plain") || base.PatternsMatch("annotations.example.com/token", "plain") {
		t.Fatal("path plan mutated or failed to match")
	}
}

func TestMatchSegmentsLinearTimeAgainstAdversarialDoubleStars(t *testing.T) {
	pat := collapseDoubleStars([]string{"a", "**", "*", "**", "*", "**", "*", "**", "*", "**", "z"})
	path := make([]string, 32)
	path[0] = "a"
	for i := 1; i < len(path); i++ {
		path[i] = "x"
	}

	start := time.Now()
	if matchSegments(pat, path) {
		t.Fatal("non-matching adversarial path unexpectedly matched")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Millisecond {
		t.Fatalf("matchSegments took %v on adversarial double-star pattern", elapsed)
	}

	path[len(path)-1] = "z"
	if !matchSegments(pat, path) {
		t.Fatal("matching adversarial path failed to match")
	}

	allocs := testing.AllocsPerRun(100, func() {
		_ = matchSegments(pat, path)
	})
	if allocs != 0 {
		t.Fatalf("matchSegments allocated %.1f times; want 0", allocs)
	}
}
