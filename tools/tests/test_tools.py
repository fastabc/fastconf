#!/usr/bin/env python3
"""Repository tooling regression tests; no project tags or remotes are modified."""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import textwrap
import unittest
import zipfile

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import doc_links as links
import fc


class LocalLinksTest(unittest.TestCase):
    def test_examples_and_urls(self):
        text = """[file](../a.md#heading) [external](https://example.test/no)
`[inline](missing)`
```md
[example](missing)
```
~~~
[example](missing)
~~~
[reference]: <a b.md>
![image](image.png)
"""
        self.assertEqual(
            list(links.destinations(text)),
            [
                "../a.md#heading",
                "https://example.test/no",
                "a b.md",
                "image.png",
            ],
        )

    def test_resolution_and_missing_files(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "docs").mkdir()
            (root / "a b.md").write_text("# Heading\n")
            (root / "docs/page.md").write_text(
                "# Heading\n\n"
                "[relative](../a%20b.md#heading) [root](/a%20b.md) "
                "[anchor](#heading) [broken](missing.md) [url](https://example.test/no)"
            )
            self.assertEqual(
                list(links.missing_links(root, ["docs/page.md", "deleted.md"])),
                ["docs/page.md: missing missing.md"],
            )

    def test_missing_and_duplicate_anchors(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "target.md").write_text(
                "# Intro\n\n## Section\n\n## Section\n\n## Upgrading from v1.7.0 to v1.8.0\n"
            )
            (root / "page.md").write_text(
                "[ok1](target.md#section) "
                "[ok2](target.md#section-1) "
                "[ok3](target.md#upgrading-from-v170-to-v180) "
                "[bad-cross](target.md#missing-section) "
                "[bad-local](#nonexistent)\n"
            )
            self.assertEqual(
                list(links.missing_links(root, ["page.md"])),
                [
                    "page.md: missing anchor target.md#missing-section",
                    "page.md: missing anchor #nonexistent",
                ],
            )


class ReleaseNotesTest(unittest.TestCase):
    changelog = """# Changelog
## [Unreleased]
Pending work.
## [v2.0.0-rc.1]
### Added
- 新功能。
## [v1.5.0] — 2026-11-01
### Fixed
- Fix.
"""

    def test_exact_version_and_last_section(self):
        self.assertEqual(fc.release_notes(self.changelog, "v2.0.0-rc.1"), "### Added\n- 新功能。\n")
        self.assertEqual(fc.release_notes(self.changelog, "v1.5.0"), "### Fixed\n- Fix.\n")

    def test_missing_unreleased_empty_and_duplicate(self):
        for text, version in [
            (self.changelog, "v1.5"),
            (self.changelog, "Unreleased"),
            ("## [v1.5.0]\n\n## [Unreleased]\nPending", "v1.5.0"),
            (self.changelog + "\n## [v1.5.0]\nDuplicate", "v1.5.0"),
        ]:
            with self.subTest(version=version, text=text):
                with self.assertRaises(ValueError):
                    fc.release_notes(text, version)


def is_candidate(line):
    return line.startswith("github.com/fastabc/fastconf v1.2.0 ") or line.startswith(
        "github.com/fastabc/fastconf v1.2.0/go.mod "
    )


class MergeSumsTest(unittest.TestCase):
    def test_merge_preserves_go_order(self):
        ordinary = "ex v1.9.0/go.mod h1:a=\nex v1.14.1 h1:b=\n"
        real = "github.com/fastabc/fastconf v1.2.0 h1:REAL=\n"
        self.assertEqual(
            fc.merge_sums(real, ordinary + "github.com/fastabc/fastconf v1.2.0 h1:SYNTH=\n", is_candidate),
            ordinary + real,
        )

    def test_merge_drops_synthetic_without_original(self):
        self.assertEqual(fc.merge_sums("", "github.com/fastabc/fastconf v1.2.0 h1:SYNTH=\n", is_candidate), "")

    def test_merge_matches_exact_module_and_version(self):
        original = (
            "github.com/fastabc/fastconf v1.2.0 h1:REAL=\ngithub.com/fastabc/fastconf v1.2.0/go.mod h1:MOD=\n"
        )
        updated = "github.com/fastabc/fastconf v1.1.0 h1:OLD=\ngithub.com/fastabc/fastconf v1.2.0/go.mod h1:SYNTH=\ngithub.com/fastabc/fastconf/sub v1.2.0 h1:OTHER=\n"
        want = updated.replace("h1:SYNTH=", "h1:MOD=")
        self.assertEqual(fc.merge_sums(original, updated, is_candidate), want)


MODULE = "github.com/fastabc/fastconf"
ROOT = Path(__file__).resolve().parents[2]


class RepoFixture(unittest.TestCase):
    """Every command runs in an isolated repository with no project remote."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name).resolve()
        self.repo = self.tmp / "repo"
        self.bin = self.tmp / "bin"
        self.bin.mkdir()
        (self.repo / "tools").mkdir(parents=True)
        for name in (
            "Makefile",
            "tools/fc.py",
            "tools/doc_links.py",
            "tools/check-imports.go",
        ):
            shutil.copy2(ROOT / name, self.repo / name)
        self.env = dict(
            os.environ,
            PATH=str(self.bin) + os.pathsep + os.environ["PATH"],
            GOWORK="off",
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
            GIT_AUTHOR_NAME="test",
            GIT_AUTHOR_EMAIL="test@example.test",
            GIT_COMMITTER_NAME="test",
            GIT_COMMITTER_EMAIL="test@example.test",
        )
        for key in ("VERSION", "BASE", "API_VERSION", "MAKEFLAGS", "MAKEOVERRIDES", "GIT_DIR", "GIT_WORK_TREE"):
            self.env.pop(key, None)
        self.git("init", "-q")
        self.write("go.mod", f"module {MODULE}\n\ngo 1.24.0\n")
        self.write("sub/go.mod", f"module {MODULE}/sub\n\ngo 1.24.0\n")

    def write(self, path, text):
        dest = self.repo / path
        dest.parent.mkdir(exist_ok=True, parents=True)
        dest.write_text(text)
        return dest

    def stub(self, name, source):
        path = self.write(
            name,
            "#!/usr/bin/env python3\nimport os,sys,subprocess,shutil\nfrom pathlib import Path\n"
            + textwrap.dedent(source),
        )
        path.chmod(0o755)
        return path

    def invoke(self, *cmd, code=0, **env):
        proc = subprocess.run(
            cmd,
            cwd=self.repo,
            env=dict(self.env, **env),
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            timeout=120,
        )
        if code is None:
            self.assertNotEqual(proc.returncode, 0, (cmd, proc.stdout))
        else:
            self.assertEqual(proc.returncode, code, (cmd, proc.stdout))
        return proc.stdout

    def git(self, *args):
        return self.invoke("git", *args).strip()

    def commit(self, tag=None):
        self.git("add", ".")
        self.git("commit", "-qm", "fixture")
        if tag:
            self.git("tag", tag)

    def cli(self, *args, **kw):
        return self.invoke(sys.executable, "-B", "tools/fc.py", *args, **kw)


class CommandsTest(RepoFixture):
    def test_fastrelease_qualification_modes(self):
        tool = self.stub(self.bin / "fastrelease", "import json\nprint(json.dumps(sys.argv[1:]))")
        self.env.update(FASTRELEASE=str(tool), FASTRELEASE_REF="frozen", FASTRELEASE_TARGET="sub")
        for mode, marker in (("source", "--source-mode"), ("candidate", None), ("published", "--published")):
            args = json.loads(self.invoke("make", "-s", "fastrelease-qualify", QUALIFY_MODE=mode,
                                          FASTRELEASE_VERSION="v1.12.0"))
            self.assertEqual(args[0], "qualify")
            self.assertEqual(args[args.index("--target") + 1], "sub")
            self.assertEqual(args[args.index("--version") + 1], "v1.12.0")
            self.assertEqual("--ref" in args, mode != "published")
            if "--ref" in args:
                self.assertEqual(args[args.index("--ref") + 1], "frozen")
            for flag in ("--source-mode", "--published"):
                self.assertEqual(flag in args, flag == marker)
            self.assertIn("--trust-fixtures", args)
            self.assertIn("--network", args)
        for mode in ("candidate", "published", "typo"):
            self.invoke("make", "-s", "fastrelease-qualify", QUALIFY_MODE=mode,
                        FASTRELEASE_VERSION="auto", code=None)

    def test_api_baseline_transition(self):
        tool = self.stub(self.bin / "fastrelease", "import json\nprint(json.dumps(sys.argv[1:]))")
        self.env.update(FASTRELEASE=str(tool))
        pending = self.invoke("make", "-s", "api-check", API_PREFETCH="1")
        self.assertIn("skipped comparison while establishing v1.11.0", pending)

        # Explicit bases and later releases must still reach FastRelease,
        # even when the checkout lacks the corresponding tag.
        for env, base, target in (
            ({"BASE": "v1.10.0"}, "v1.10.0", "v1.11.0"),
            ({"BASE": "v1.11.0"}, "v1.11.0", "v1.11.0"),
            ({"VERSION": "v1.11.1"}, "v1.11.0", "v1.11.1"),
            ({"VERSION": "v1.11.1", "API_VERSION": "v1.12.0"}, "v1.11.0", "v1.12.0"),
        ):
            with self.subTest(env=env):
                args = json.loads(self.invoke("make", "-s", "api-check", **env))
                self.assertEqual(args[args.index("--base") + 1], base)
                self.assertEqual(args[args.index("--version") + 1], target)

        self.commit("v1.11.0")
        calls = self.invoke("make", "-s", "api-check", API_PREFETCH="1").splitlines()
        prefetch, check = map(json.loads, calls)
        self.assertEqual([prefetch[0], check[0]], ["prefetch", "api-check"])
        for args in (prefetch, check):
            self.assertEqual(args[args.index("--base") + 1], "v1.11.0")
        self.assertEqual(check[check.index("--version") + 1], "v1.11.0")

    def test_api_check_fastrelease_flags(self):
        tool = self.stub(self.bin / "fastrelease", "import json\nprint(json.dumps(sys.argv[1:]))")
        self.env.update(FASTRELEASE=str(tool))
        out = self.invoke("make", "-s", "api-check", BASE="v1.9.0", API_VERSION="v1.10.0")
        args = json.loads(out)
        self.assertEqual(args[0], "api-check")
        self.assertEqual(args[args.index("--base") + 1], "v1.9.0")
        self.assertEqual(args[args.index("--version") + 1], "v1.10.0")
        self.assertIn("--trust-source", args)
        self.assertIn("--tool-network", args)
        self.assertNotIn("--skip-pin-only", args)

        fast = json.loads(
            self.invoke(
                "make",
                "-s",
                "api-check",
                BASE="v1.9.0",
                API_VERSION="v1.10.0",
                API_SKIP_PIN_ONLY="1",
                API_JOBS="2",
                FASTRELEASE_TARGET="sub",
                FASTRELEASE_APIDIFF="/tmp/pinned-apidiff",
            )
        )
        self.assertIn("--skip-pin-only", fast)
        self.assertEqual(fast[fast.index("--jobs") + 1], "2")
        self.assertEqual(fast[fast.index("--target") + 1], "sub")
        self.assertEqual(fast[fast.index("--apidiff") + 1], "/tmp/pinned-apidiff")
        self.assertNotIn("--tool-network", fast)

        prefetched = [
            json.loads(line)
            for line in self.invoke(
                "make", "-s", "api-check", BASE="v1.9.0", API_VERSION="v1.10.0", API_PREFETCH="1"
            ).splitlines()
        ]
        self.assertEqual([cmd[0] for cmd in prefetched], ["prefetch", "api-check"])
        self.assertEqual(prefetched[0][prefetched[0].index("--base") + 1], "v1.9.0")
        self.assertEqual(prefetched[0][prefetched[0].index("--target") + 1], "all")
        self.assertIn("--network", prefetched[0])

        skipped = self.invoke("make", "-s", "api-check", BASE="none")
        self.assertIn("BASE=none", skipped)

    def test_bench_guard(self):
        self.stub(
            self.bin / "go",
            """
            print(os.environ["SAMPLE"])
            sys.exit(int(os.getenv("EXIT",0)))
        """,
        )
        self.env.update(MAX_NS_PER_OP="5", MAX_ALLOCS="0")
        good = "BenchmarkGet 100 4.00 ns/op 0 B/op 0 allocs/op"
        bad = "BenchmarkGet-4 100 6.00 ns/op 0 B/op 0 allocs/op"
        noise = "BenchmarkGetWarmState-4 100 9.00 ns/op 0 B/op 0 allocs/op"
        self.cli("bench-guard", SAMPLE=good.replace("4.00", "5.00"))
        for sample in (
            bad,
            good.replace("4.00", "5.01"),
            good.replace("0 allocs", "1 allocs"),
            "PASS",
            noise,
            good + "\n" + bad,
            bad + "\n" + good,
            good + "\nBenchmarkGet-2 100 4.00 ns/op 0 B/op",
        ):
            self.cli("bench-guard", SAMPLE=sample, code=None)
        self.assertIn("OK samples=2", self.cli("bench-guard", SAMPLE="\n".join([good, good, noise])))
        for budget in ("", "invalid", "-1", "5ms"):
            self.assertIn("invalid budget", self.cli("bench-guard", MAX_NS_PER_OP=budget, code=2))
        self.assertIn("invalid budget", self.cli("bench-guard", MAX_ALLOCS="0.5", code=2))
        self.assertIn("compiler failed", self.cli("bench-guard", SAMPLE="compiler failed", EXIT="3", code=3))

    def test_vuln_scans_every_module_after_failure(self):
        scanner = self.stub(
            self.bin / "scanner",
            """
            if sys.argv[1]=="-version": sys.exit(0)
            print("scanned:", Path.cwd())
            mode = os.environ["MODE"]
            if Path.cwd().name!="sub" and mode!="clean":
                print("from the Go standard library" if mode=="stdlib" else "other failure",file=sys.stderr)
                sys.exit(3)
        """,
        )
        self.stub(
            self.bin / "go",
            """
            assert sys.argv[1]=="install"
            shutil.copy2(os.environ["SCANNER"],Path(os.environ["GOBIN"])/"govulncheck")
        """,
        )
        for mode in ("clean", "stdlib", "other"):
            result = self.cli("vuln", MODE=mode, SCANNER=str(scanner), code=0 if mode == "clean" else 1)
            self.assertEqual(result.count("scanned:"), 2)
            self.assertEqual("ensure Go toolchain is updated" in result, mode == "stdlib")

    def test_workspace_and_lint(self):
        (self.repo / ".git").rename(self.tmp / "git")
        self.cli("modules", "test", code=None)
        (self.tmp / "git").rename(self.repo / ".git")
        self.write(".golangci.yml", "")
        self.write("benchmarks/compare/go.mod", "module example.com/compare\n\ngo 1.24.0\n")
        lint = self.stub(
            self.bin / "lint stub",
            """
            assert os.environ["GOWORK"]=="off"
            assert sys.argv[1:4]==["argument with spaces","run","--config"] and Path(sys.argv[4]).is_file()
            assert sys.argv[5:]==["--timeout=5m","./..."]
            print("linted:",Path.cwd())
            sys.exit(int(Path.cwd().name==os.getenv("FAIL_MODULE")))
        """,
        )
        args = ("--", lint, "argument with spaces")
        for mode in ("", "compare"):
            result = self.cli("modules", "lint", *args, FAIL_MODULE=mode, code=1 if mode else 0)
            self.assertEqual(result.count("linted:"), 3)
            self.assertIn(str(self.repo / "benchmarks/compare"), result)
        result = self.cli("modules", "lint", "sub", *args)
        self.assertEqual(result.count("linted:"), 1)
        self.assertIn(str(self.repo / "sub"), result)
        self.assertIn("unknown module: missing", self.cli("modules", "lint", "missing", *args, code=2))
        self.write("go.mod", f"module {MODULE}\n\ngo 1.24.0\nrequire {MODULE}/sub v1.1.0\n")
        self.write("sub/go.mod", f"module {MODULE}/sub\n\ngo 1.24.0\nrequire {MODULE} v1.2.0\n")
        stub = self.stub(
            self.bin / "workspace stub",
            """
            assert sys.argv[1]=="argument with spaces"
            print(os.environ["GOWORK"],flush=True)
            subprocess.run(["go","work","edit","-json"],check=True)
            sys.exit(int(os.environ["STATUS"]))
        """,
        )
        for code in (0, 7):
            workspace, data = self.cli(
                "modules", "exec", stub, "argument with spaces", STATUS=str(code), code=code
            ).split("\n", 1)
            self.assertFalse(Path(workspace).exists())
            self.assertEqual(
                {(r["Old"]["Path"], r["Old"]["Version"]): r["New"]["Path"] for r in json.loads(data)["Replace"]},
                {(MODULE, "v1.2.0"): str(self.repo) + "/.", (MODULE + "/sub", "v1.1.0"): str(self.repo / "sub")},
            )

    def test_moved_untracked_format_and_docs(self):
        (self.repo / "tools/check-imports.go").unlink()
        old = self.write("old.go", "package example\n")
        self.git("add", "old.go")
        old.unlink()
        self.cli("repo", "fmt")
        name = "new package/new.go"
        self.write(name, "package example\nfunc value()int{return 1}\n")
        self.assertIn(name, self.cli("repo", "fmt", code=None))
        self.invoke("gofmt", "-w", name)
        formatter = self.stub(
            self.bin / "formatter stub",
            """
            assert sys.argv[1:3]==["fmt","--config"]
            assert sys.argv[4:]==["--diff","new package/new.go"]
            sys.exit(int(os.environ["STATUS"]))
        """,
        )
        for code in (0, 1):
            self.cli("repo", "fmt", formatter, STATUS=str(code), code=code)
        current = fc.default_version(self.repo)
        self.write("CHANGELOG.md", f"## [{current}]\nChanges.\n")
        link = f"[{current}](CHANGELOG.md#{links.slugify_heading(current)})\n"
        self.write("README.md", link + "[source](new%20package/new.go)\n")
        self.invoke(sys.executable, "-B", "tools/doc_links.py")
        self.write("README.md", link + "[broken](missing.md)\n")
        self.assertIn("README.md: missing missing.md", self.invoke(sys.executable, "-B", "tools/doc_links.py", code=None))

    def test_release_version_drift(self):
        self.write("Makefile", "VERSION ?= v1.2.0\n")
        log = "## [Unreleased]\n## [v1.2.0]\nChanges.\n## [v1.1.0]\nOlder.\n"
        self.write("CHANGELOG.md", log)
        self.write("README.zh.md", "[v1.2.0](CHANGELOG.md#v120)\n")
        self.write("docs/install.md", f"Upgrading from v1.1.0\ngo get {MODULE}/sub@v1.2.0\n")
        command = (sys.executable, "-B", "tools/doc_links.py")
        self.invoke(*command, VERSION="v1.1.0")
        self.write("README.zh.md", "[v1.1.0](CHANGELOG.md#v110)\n")
        self.write("docs/install.md", f"go install {MODULE}/cmd/foo@v1.1.0\n")
        self.write("CHANGELOG.md", "## [v1.3.0]\nFuture.\n" + log)
        out = self.invoke(*command, code=None)
        for source in ("README.zh.md:", "docs/install.md:1:", "CHANGELOG.md:"):
            self.assertIn(source, out)
        self.invoke(*command, "docs/install.md")  # explicit paths check links only
        self.write("sub/go.mod", f"module {MODULE}/sub\n\ngo 1.24.0\nrequire {MODULE} v1.1.0\n")
        self.assertIn("sub/go.mod:", self.cli("repo", "deps", VERSION="v1.1.0", code=None))

    def test_go_ast_tracks_nested_boundaries(self):
        self.write("internal/coalesce/coalesce.go", "package coalesce\n")
        self.write("integrations/log/slogbridge/slogbridge.go", "package slogbridge\n")
        bad = f'package sub\nimport _ "{MODULE}/internal/scan"\n'
        self.write("sub/file.go", bad)
        self.git("add", "sub")
        self.assertIn("internal/scan", self.cli("repo", "deps", code=None))
        self.write("sub/file.go", bad.replace("/internal/scan", "/sub/internal/local"))
        self.write("sub/new.go", bad)
        self.assertIn("internal/scan", self.cli("repo", "deps", code=None))
        self.write(
            "sub/new.go", f'package sub\n// import "{MODULE}/internal/scan"\nconst text="{MODULE}/internal/scan"\n'
        )
        self.write("sub/README.md", bad)
        self.write("sub/skip_test.go", bad)
        self.write("benchmarks/compare/main.go", bad)
        self.write("sub/nested/go.mod", f"module {MODULE}/sub/nested\n\ngo 1.24.0\n")
        nested = bad.replace("/internal/scan", "/sub/nested/internal/pkg")
        self.write("sub/nested/file.go", nested)
        self.cli("repo", "deps")
        path = "sub/platform_windows.go"
        for source, error in [
            (
                f"//go:build windows\n\npackage sub\nimport alias `{MODULE}/internal/platform`\n",
                "internal/platform",
            ),
            (nested, "nested/internal/pkg"),
            ("package sub\nimport (\n", "platform_windows.go"),
        ]:
            self.write(path, source)
            self.assertIn(error, self.cli("repo", "deps", code=None))
        self.git("add", path)
        (self.repo / path).unlink()
        self.cli("repo", "deps")

    def test_archive_matrix_and_checksums(self):
        self.write("LICENSE", "fixture")
        self.write("README.md", "fixture")
        targets = ["fastconfctl-linux-amd64", "fastconfctl-windows-amd64"]
        for target, ext in zip(targets, ("", ".exe")):
            self.write("build/" + target + ext, "binary")
            self.cli("dist", "archive", target, VERSION="v1.1.0")
        old = self.write("dist/obsolete.tar.gz", "not part of the matrix")
        self.cli("dist", "checksums", *targets, VERSION="v1.1.0")
        self.assertNotIn(old.name, self.cli("dist", "verify"))
        files = list((self.repo / "dist").glob("fastconfctl_*"))
        self.assertEqual(len(files), 2)
        for file in files:
            with zipfile.ZipFile(file) if file.suffix == ".zip" else tarfile.open(file) as data:
                paths = data.namelist() if file.suffix == ".zip" else data.getnames()
                exe = "fastconfctl.exe" if file.suffix == ".zip" else "fastconfctl"
                self.assertEqual({Path(p).name for p in paths}, {exe, "README.md", "LICENSE"})
        files[0].write_bytes(b"tampered")
        self.cli("dist", "verify", code=None)


class CandidateTest(RepoFixture):
    def test_offline_candidate_including_baseline_and_future_floor(self):
        self.env.update(GOPROXY="off", VERSION="v1.1.0", GOTOOLCHAIN="local")
        self.write("config.go", 'package fastconf\nconst Value="candidate"\n')
        self.write("sub/go.mod", f"module {MODULE}/sub\n\ngo 1.24.0\n\nrequire {MODULE} v1.1.0\n")
        self.write(
            "sub/config_test.go",
            f'''package sub
import ("testing"; "{MODULE}")
func TestCandidate(t *testing.T) {{ if fastconf.Value!="candidate" {{ t.Fatal("not candidate") }} }}
''',
        )
        preserved = [
            f"{m} {v} h1:{'C' * 43}="
            for m, v in (
                (MODULE, "v1.0.0"),
                (MODULE, "v1.0.0/go.mod"),
                (MODULE, "v0.20.0"),
                (MODULE + "/external", "v1.1.0"),
                ("example.com/third", "v1.0.0"),
            )
        ]
        baseline = [f"{m} v1.1.0{s} h1:{'A' * 43}=" for m in (MODULE, MODULE + "/sub") for s in ("", "/go.mod")]
        original = "\n".join(baseline + preserved) + "\n"
        for name in ("go.sum", "sub/go.sum", "testdata/go.sum"):
            self.write(name, original)
        self.commit("v1.0.0")
        self.write("benchmarks/compare/go.mod", "module example.com/compare\n\ngo 1.24.0\n")
        self.assertEqual(fc.discover(self.repo), [".", "sub"])
        probe = self.stub(
            self.bin / "probe",
            """
            import zipfile
            from urllib.parse import urlsplit,unquote
            assert os.environ["GOWORK"]=="off"
            proxy = Path(unquote(urlsplit(os.environ["GOPROXY"].split(",")[0]).path))
            original = Path("testdata/go.sum").read_text().splitlines()
            preserved = Path("go.sum").read_text().splitlines()
            assert len(original)==9 and preserved==original[4:]
            generated = Path("sub/go.sum").read_text().splitlines()
            assert set(preserved)<=set(generated) and not set(original[:4]).intersection(generated)
            for module in ("github.com/fastabc/fastconf","github.com/fastabc/fastconf/sub"):
                with zipfile.ZipFile(proxy/module/"@v/v1.1.0.zip") as z:
                    prefix=module+"@v1.1.0/"
                    assert z.read(prefix+"go.sum").decode().splitlines()==preserved
                    if not module.endswith("/sub"):
                        assert not any("/benchmarks/" in n for n in z.namelist())
                        assert z.read(prefix+"testdata/go.sum").decode().splitlines()==original
            subprocess.run(["go","-C","sub","test","-mod=readonly","./..."],check=True)
        """,
        )
        self.cli("candidate", "--", probe)
        self.assertEqual(self.git("diff"), "")
        self.write("added/go.mod", f"module {MODULE}/added\n\ngo 1.24.0\n")
        self.cli(
            "candidate",
            "--",
            sys.executable,
            "-c",
            """import subprocess
from pathlib import Path
assert Path('added/go.mod').is_file()
assert subprocess.call(['git','cat-file','-e','v1.0.0:sub/go.mod'])==0
assert subprocess.call(['git','cat-file','-e','v1.0.0:added/go.mod'])!=0
""",
            BASE="v1.0.0",
        )
        self.cli("candidate", "--", "true", BASE="v9.9.9", code=None)
        self.write("future/go.mod", f"module {MODULE}/future\n\ngo 1.99.0\n\nrequire {MODULE} v1.1.0\n")
        text = self.cli(
            "candidate",
            "--",
            sys.executable,
            "-c",
            "from pathlib import Path; assert not Path('future/go.sum').exists() and 'v1.1.0 h1:' in Path('sub/go.sum').read_text()",
        )
        self.assertIn("skip future (go 1.99.0", text)

    def test_candidate_goproxy_fallback(self):
        self.env.update(REAL_GO=shutil.which("go"), VERSION="v1.1.0", GOTOOLCHAIN="local")
        self.env.pop("GOPROXY", None)
        self.stub(
            self.bin / "go",
            """
            if sys.argv[1:] == ["env", "GOPROXY"]:
                print(os.environ.get("TEST_GO_ENV_GOPROXY", ""))
            else:
                os.execv(os.environ["REAL_GO"], ["go", *sys.argv[1:]])
        """,
        )
        self.commit("v1.0.0")
        probe = self.stub(
            self.bin / "probe",
            """
            parts = os.environ["GOPROXY"].split(",", 1)
            assert parts[0].startswith("file://"), parts
            print(parts[1])
        """,
        )
        for name, extra_env, want in (
            ("explicit", {"GOPROXY": "direct"}, "direct"),
            (
                "go-env",
                {"TEST_GO_ENV_GOPROXY": "https://proxy.example.test,direct"},
                "https://proxy.example.test,direct",
            ),
            ("default", {"TEST_GO_ENV_GOPROXY": ""}, "https://proxy.golang.org,direct"),
        ):
            with self.subTest(name=name):
                out = self.cli("candidate", "--", probe, **extra_env)
                self.assertEqual(out.splitlines()[-1], want)


if __name__ == "__main__":
    unittest.main()
