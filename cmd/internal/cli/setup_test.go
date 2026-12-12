package cli_test

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/cmd/internal/cli"
)

func TestFlags_BaseOnlyRejectsProfile(t *testing.T) {
	if _, err := (cli.Flags{BaseOnly: true, Profile: "prod"}).Options(); err == nil {
		t.Fatal("base-only flags accepted an explicit profile")
	}
}

func TestRegisterFlags_Defaults(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var f cli.Flags
	cli.RegisterFlags(fs, &f)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f.Dir != fastconf.DefaultDir {
		t.Errorf("Dir default: want %q, got %q", fastconf.DefaultDir, f.Dir)
	}
	if f.Profile != "" {
		t.Errorf("Profile default: want empty, got %q", f.Profile)
	}
	if f.Strict {
		t.Error("Strict default: want false")
	}
	if len(f.Providers) != 0 {
		t.Errorf("Providers default: want empty, got %v", f.Providers)
	}
}

// TestRegisterFlags_StrictUsageMatchesSemantics verifies that -strict governs
// overlay/merge strictness only; it must not promise unknown-key rejection.
func TestRegisterFlags_StrictUsageMatchesSemantics(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var f cli.Flags
	cli.RegisterFlags(fs, &f)
	usage := fs.Lookup("strict").Usage
	if strings.Contains(usage, "unknown key") {
		t.Fatalf("-strict usage promises unknown-key detection it does not perform: %q", usage)
	}
	for _, want := range []string{"extension", "merge"} {
		if !strings.Contains(usage, want) {
			t.Errorf("-strict usage %q should mention %q", usage, want)
		}
	}
}

func TestRegisterFlags_ParseAll(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var f cli.Flags
	cli.RegisterFlags(fs, &f)
	args := []string{
		"-dir", "/tmp/cfg",
		"-profile", "prod",
		"-strict",
		"-provider", "env=APP_",
		"-provider", `vault={"path":"secret/db"}`,
	}
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f.Dir != "/tmp/cfg" || f.Profile != "prod" || !f.Strict {
		t.Errorf("unexpected flag values: %+v", f)
	}
	if len(f.Providers) != 2 {
		t.Fatalf("Providers: want 2, got %d", len(f.Providers))
	}
}

func TestLoadConfig_WithDir(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "base", "10-app.yaml"), "name: testapp\nport: 8080\n")
	mgr, err := cli.NewManager[map[string]any](context.Background(), cli.Flags{Dir: dir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	got := mgr.Get()
	if got == nil {
		t.Fatal("Get: nil")
		return
	}
	if (*got)["name"] != "testapp" {
		t.Errorf("name: want testapp, got %v", (*got)["name"])
	}
}

func TestLoadConfig_NotADir(t *testing.T) {
	_, err := cli.NewManager[map[string]any](context.Background(), cli.Flags{Dir: "/no/such/path"})
	if err == nil {
		t.Fatal("expected error for missing dir")
	}
}

func TestProviderFlags_Apply_EnvAndJSON(t *testing.T) {
	pf := cli.ProviderFlags{"env=APP_", `dotenv={"prefix":"APP_"}`}
	var opts []fastconf.Option
	if err := pf.Apply(&opts); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(opts) != 2 {
		t.Fatalf("opts: want 2, got %d", len(opts))
	}
}

// the CLI resolves provider names from its own map; unknown
// names fail at parse time and list the known ones.
func TestProviderFlags_Apply_UnknownName(t *testing.T) {
	var opts []fastconf.Option
	err := cli.ProviderFlags{"nope=x"}.Apply(&opts)
	if err == nil || !strings.Contains(err.Error(), "env") {
		t.Fatalf("Apply(nope) = %v; want an error listing known providers", err)
	}
}

func TestProviderFlags_Apply_BadSpec(t *testing.T) {
	pf := cli.ProviderFlags{"=missing-name"}
	var opts []fastconf.Option
	if err := pf.Apply(&opts); err == nil {
		t.Fatal("expected error for empty name")
	}
}

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterLoadFlags(t *testing.T) {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	cli.RegisterLoadFlags(fs, new(cli.Flags))
	for _, name := range []string{"dir", "strict", "provider", "profile"} {
		if fs.Lookup(name) == nil {
			t.Errorf("missing -%s", name)
		}
	}
	if fs.Lookup("unredacted") != nil {
		t.Fatal("load-only commands must not offer -unredacted")
	}
}

func TestProviderFlagsRejectInvalidSpecs(t *testing.T) {
	for _, tc := range []struct{ spec, want string }{
		{"dotenv=  {prefix:APP_}", "invalid JSON"},
		{`env={"prefix":"APP_"} {}`, "invalid JSON"},
		{"file={", "invalid JSON"},
		{`env={"prefx":"APP_"}`, "unknown field"},
		{`env={"prefix":null}`, "prefix must be a string"},
		{`env={"value":false}`, "value must be a string"},
		{`dotenv={"paths":"app.env"}`, "paths must be an array"},
		{`dotenv={"paths":["ok",false]}`, "paths[1]"},
		{`dotenv={"value":"a","paths":["b"]}`, "either paths or value"},
		{`dotenv={"path":"missing"}`, "unknown field"},
	} {
		var opts []fastconf.Option
		err := cli.ProviderFlags{tc.spec}.Apply(&opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(opts) != 0 {
			t.Errorf("Apply(%q) = %v (%d options); want %q, no options", tc.spec, err, len(opts), tc.want)
		}
	}
}

func loadProvider(t *testing.T, spec string) map[string]any {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "base", "app.yaml"), "{}\n")
	opts, err := (cli.Flags{Dir: dir, BaseOnly: true, Providers: cli.ProviderFlags{spec}}).Options()
	if err != nil {
		t.Fatal(err)
	}
	state, err := fastconf.Load[map[string]any](t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return state.Map()
}

func TestEnvProvider_AcceptsPrefixJSON(t *testing.T) {
	t.Setenv("FCSCOPE_ALLOWED", "ok")
	t.Setenv("FCOTHER_UNRELATED", "ignored")
	for _, spec := range []string{
		"env=FCSCOPE_", `env={"prefix":"FCSCOPE_"}`, `env={"value":"FCSCOPE_"}`,
		`env= {"prefix":"FCSCOPE_","value":"FCOTHER_"}`,
	} {
		if got := loadProvider(t, spec); len(got) != 1 || got["allowed"] != "ok" {
			t.Errorf("spec %q did not select only FCSCOPE_ALLOWED", spec)
		}
	}
}

func TestDotenvProvider_AcceptsOrderedPaths(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a=1.env"), filepath.Join(dir, "second.env")
	mustWrite(t, first, "FCDOTENV_FIRST=1\nFCDOTENV_KEY=old\n")
	mustWrite(t, second, "FCDOTENV_KEY=new\nUNRELATED=ignored\n")
	cfg, err := json.Marshal(map[string]any{"prefix": "FCDOTENV_", "paths": []string{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	if got := loadProvider(t, "dotenv="+string(cfg)); len(got) != 2 || got["first"] != "1" || got["key"] != "new" {
		t.Fatalf("ordered paths did not preserve prefix and precedence: %v", got)
	}
	if got := loadProvider(t, "dotenv="+first); len(got) != 1 || got["fcdotenv"] == nil {
		t.Fatal("plain path containing '=' should still load without a prefix")
	}
}
