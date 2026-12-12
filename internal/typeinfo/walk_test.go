package typeinfo_test

import (
	"reflect"
	"testing"

	"github.com/fastabc/fastconf/internal/typeinfo"
)

type Inner struct {
	A string `json:"a"`
	B int    `yaml:"b"`
}

type Outer struct {
	Name  string           `json:"name"`
	Inner Inner            `json:"inner"`
	PtrIn *Inner           `json:"ptr_in"`
	Slice []Inner          `json:"slice"`
	Map   map[string]Inner `json:"map"`
	Anon  struct {
		Hidden string `json:"hidden"`
	}
	private string //nolint:unused
}

type Embedded struct {
	Secret string `json:"secret"`
}

type UsesEmbed struct {
	Embedded
}

type pathCollector struct{ paths []string }

func (v *pathCollector) collect(p string, _ []int, _ reflect.StructField) bool {
	v.paths = append(v.paths, p)
	return true
}

func TestWalk_FieldDiscovery(t *testing.T) {
	var cv pathCollector
	typeinfo.Walk(reflect.TypeOf(Outer{}), cv.collect)
	want := []string{
		"name",
		"inner", "inner.a", "inner.b",
		"ptr_in", "ptr_in.a", "ptr_in.b",
		"slice",
		"map",
		"anon", "anon.hidden",
	}
	if len(cv.paths) != len(want) {
		t.Fatalf("paths=%v\nwant=%v", cv.paths, want)
	}
	for i := range want {
		if cv.paths[i] != want[i] {
			t.Errorf("path[%d]=%q want %q", i, cv.paths[i], want[i])
		}
	}
}

func TestWalk_AnonymousEmbedFlattensChildren(t *testing.T) {
	var cv pathCollector
	typeinfo.Walk(reflect.TypeOf(UsesEmbed{}), cv.collect)
	want := []string{"", "secret"}
	if len(cv.paths) != len(want) {
		t.Fatalf("paths=%v\nwant=%v", cv.paths, want)
	}
	for i := range want {
		if cv.paths[i] != want[i] {
			t.Errorf("path[%d]=%q want %q", i, cv.paths[i], want[i])
		}
	}
}

type Recursive struct {
	Name string     `json:"name"`
	Next *Recursive `json:"next"`
}

func TestWalk_RecursiveTypeStopsAtCycle(t *testing.T) {
	var cv pathCollector
	typeinfo.Walk(reflect.TypeOf(Recursive{}), cv.collect)
	want := []string{"name", "next"}
	if !reflect.DeepEqual(cv.paths, want) {
		t.Fatalf("paths=%v want=%v", cv.paths, want)
	}
}

func TestCache_HitsAfterFirstCompute(t *testing.T) {
	c := typeinfo.NewCache[int]()
	calls := 0
	fn := func() int { calls++; return 42 }
	c.GetOrCompute(reflect.TypeOf(Outer{}), fn)
	c.GetOrCompute(reflect.TypeOf(Outer{}), fn)
	if calls != 1 {
		t.Fatalf("calls=%d want 1", calls)
	}
}

func TestWalk_AcceptsClosure(t *testing.T) {
	type X struct {
		A int
		B string
	}
	var got []string
	typeinfo.Walk(reflect.TypeOf(X{}), func(_ string, _ []int, f reflect.StructField) bool {
		got = append(got, f.Name)
		return true
	})
	if !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Errorf("got %v, want [A B]", got)
	}
}

func TestWalk_CallbackSkipsDescendants(t *testing.T) {
	var paths []string
	typeinfo.Walk(reflect.TypeOf(Outer{}), func(path string, _ []int, _ reflect.StructField) bool {
		paths = append(paths, path)
		return false
	})
	want := []string{"name", "inner", "ptr_in", "slice", "map", "anon"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths=%v want=%v", paths, want)
	}
}
