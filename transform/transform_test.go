package transform

import "testing"

func TestDeletePaths(t *testing.T) {
	root := map[string]any{
		"a": map[string]any{"b": 1, "c": 2},
		"d": 3,
	}
	if err := DeletePaths("a.b", "d", "missing.path")(root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root["d"]; ok {
		t.Errorf("d not deleted")
	}
	a := root["a"].(map[string]any)
	if _, ok := a["b"]; ok {
		t.Errorf("a.b not deleted")
	}
	if a["c"] != 2 {
		t.Errorf("a.c clobbered: %v", a["c"])
	}
}

func TestAliases_RewriteLegacyKeys(t *testing.T) {
	root := map[string]any{
		"db":    map[string]any{"dsn": "postgres://x"},
		"redis": map[string]any{"host": "old"},
		"cache": map[string]any{"redis": map[string]any{"host": "new"}},
	}
	tr := Aliases(map[string]string{
		"db.dsn":     "database.dsn",
		"redis.host": "cache.redis.host",
	})
	if err := tr(root); err != nil {
		t.Fatal(err)
	}
	if got := root["database"].(map[string]any)["dsn"]; got != "postgres://x" {
		t.Errorf("alias not applied: %v", got)
	}
	if _, ok := root["db"].(map[string]any)["dsn"]; ok {
		t.Errorf("old key not removed")
	}
	if got := root["cache"].(map[string]any)["redis"].(map[string]any)["host"]; got != "new" {
		t.Errorf("existing target clobbered: %v", got)
	}
	if _, ok := root["redis"].(map[string]any)["host"]; ok {
		t.Errorf("old redis.host not removed")
	}
}
