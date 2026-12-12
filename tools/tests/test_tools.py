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
            "tools/inventory.py",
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
        self.cli("modules", "matrix", code=None)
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
        self.assertEqual(
            json.loads(self.cli("modules", "matrix")), {"include": [{"module": "sub", "go": "1.24.0"}]}
        )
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
        self.write("README.md", "[source](new%20package/new.go)\n")
        self.cli("repo", "docs")
        self.write("README.md", "[broken](missing.md)\n")
        self.assertIn("README.md: missing missing.md", self.cli("repo", "docs", code=None))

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


class ReleaseTest(RepoFixture):
    def test_immutable_tags_and_atomic_satellites_first(self):
        changelog = "".join(f"## [v1.{i}.0]\n\nNotes.\n" for i in range(3))
        self.write("CHANGELOG.md", changelog)

        def pin(tag):
            self.write("sub/go.mod", f"module {MODULE}/sub\n\ngo 1.24.0\nrequire {MODULE} {tag}\n")
            self.commit()

        pin("v1.0.0")
        initial = self.git("rev-parse", "HEAD")
        for tag in ("bad", "v01.0.0", "v1.0.0-01", "v1.0.0+meta", "v1.1.0"):
            self.cli("release", tag, "--dry-run", code=None)
        for invalid in ("## [Unreleased]\nPending", "## [v1.0.0]\n", "## [v1.0.0]\nOne\n## [v1.0.0]\nTwo"):
            self.write("CHANGELOG.md", invalid)
            self.cli("release", "v1.0.0", "--dry-run", code=None)
        self.write("CHANGELOG.md", changelog)
        self.assertEqual(self.cli("release", "v1.0.0", "--dry-run").splitlines(), ["v1.0.0", "sub/v1.0.0"])
        self.cli("release", "v1.0.0", "--p", code=2)
        self.assertEqual(self.git("tag"), "")
        self.cli("release", "v1.0.0")
        self.cli("release", "v1.0.0")
        self.cli("release", "v1.0.0", "--force", code=None)
        self.write("pending", "untracked")
        self.cli("release", "v1.0.0", code=None)
        (self.repo / "pending").unlink()
        self.write("new/go.mod", f"module {MODULE}/new\n\ngo 1.24.0\n")
        self.commit()
        self.cli("release", "v1.0.0", code=None)
        self.assertEqual(self.git("tag").splitlines(), ["sub/v1.0.0", "v1.0.0"])
        for tag in self.git("tag").splitlines():
            self.assertEqual(self.git("rev-list", "-n1", tag), initial)
            self.assertEqual(self.git("cat-file", "-t", "refs/tags/" + tag), "tag")
        pin("v1.1.0")
        self.cli("release", "v1.1.0")
        for tag in ("new/v1.1.0", "sub/v1.1.0", "v1.1.0"):
            self.assertEqual(self.git("rev-list", "-n1", tag), self.git("rev-parse", "HEAD"))
        self.write("extra/go.mod", f"module {MODULE}/extra\n\ngo 1.24.0\n")
        pin("v1.2.0")
        remote = self.tmp / "remote.git"
        self.git("init", "--bare", "-q", remote)
        self.git("remote", "add", "origin", remote)
        self.git("config", "push.followTags", "true")
        self.stub(
            remote / "hooks/pre-receive",
            """
            lines=sys.stdin.read().splitlines()
            if Path("reject-satellites").exists(): sys.exit(1)
            if any(line.endswith(" refs/tags/v1.2.0") for line in lines):
                assert not Path("reject-root").exists() and len(lines)==1
                for module in ("extra","new","sub"):
                    subprocess.run(["git","show-ref","--verify","--quiet",f"refs/tags/{module}/v1.2.0"],check=True)
        """,
        )
        for block, count in (("reject-satellites", 0), ("reject-root", 3)):
            marker = remote / block
            marker.touch()
            self.cli("release", "v1.2.0", "--push", code=None)
            marker.unlink()
            self.assertEqual(len(self.git("--git-dir=" + str(remote), "tag").splitlines()), count)
        self.cli("release", "v1.2.0", "--push")
        self.cli("release", "v1.2.0", "--push")
        names = self.git("--git-dir=" + str(remote), "tag").splitlines()
        self.assertEqual(names, ["extra/v1.2.0", "new/v1.2.0", "sub/v1.2.0", "v1.2.0"])
        for tag in names:
            self.assertEqual(
                self.git("--git-dir=" + str(remote), "rev-list", "-n1", tag), self.git("rev-parse", "HEAD")
            )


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
        self.assertEqual(self.cli("modules", "list").splitlines(), [".", "sub"])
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

    def test_published_api_compatibility_with_real_gorelease(self):
        # Install the pinned real checker once; the fixture proxy has no external fallback.
        tool = self.tmp / "gorelease"
        subprocess.run(
            ["go", "install", fc.GORELEASE], env=dict(os.environ, GOBIN=str(self.tmp), GOWORK="off"), check=True
        )
        self.env.update(
            REAL_GO=shutil.which("go"),
            GORELEASE=str(tool),
            BASE="v1.1.0",
            VERSION="v1.2.0",
            GOPROXY=(self.tmp / "proxy").as_uri(),
            GONOSUMDB=MODULE,
            GOMODCACHE=str(self.tmp / "modcache"),
        )
        self.stub(
            self.bin / "go",
            """
            if sys.argv[1]=="install":
                shutil.copy2(os.environ["GORELEASE"],Path(os.environ["GOBIN"])/"gorelease")
            else:
                os.execv(os.environ["REAL_GO"], ["go",*sys.argv[1:]])
        """,
        )
        kept = "package fixture\nconst Kept = 1\n"
        for name in ("", "sub", "new"):
            module = MODULE + ("/" + name if name else "")
            manifest = f"module {module}\n\ngo 1.24.0\n"
            source = kept
            if name == "sub":
                manifest += f"\nrequire {MODULE} v1.2.0\n"
                source = f'package fixture\nimport _ "{MODULE}"\nconst Kept = 1\n'
            self.write(Path(name) / "go.mod", manifest)
            self.write(Path(name) / "api.go", source)
            proxy = self.tmp / "proxy" / module / "@v"
            proxy.mkdir(parents=True)
            versions = ["v1.2.0", "v1.2.0-rc.1", "v1.8.0"]
            if name != "new":
                versions.insert(0, "v1.1.0")
            (proxy / "list").write_text("\n".join(versions) + "\n")
            for candidate in versions:
                published = manifest.replace("v1.2.0", candidate)
                (proxy / (candidate + ".mod")).write_text(published)
                (proxy / (candidate + ".info")).write_text(
                    json.dumps({"Version": candidate, "Time": "2026-09-28T00:00:00Z"})
                )
                with zipfile.ZipFile(proxy / (candidate + ".zip"), "w") as z:
                    prefix = f"{module}@{candidate}/"
                    z.writestr(prefix + "go.mod", published)
                    z.writestr(
                        prefix + "api.go",
                        source + ("const Added = 2\n" if not name and candidate != "v1.1.0" else ""),
                    )
        self.git("add", "go.mod", "api.go", "sub", "tools")
        self.git("commit", "-qm", "baseline")
        self.git("tag", "v1.1.0")
        stable = kept + "const Added = 2\n"
        self.write("api.go", stable)
        self.commit("v1.2.0")

        def check(error="", **env):
            got = self.cli("candidate", "--api", code=None if error else 0, **env)
            if error:
                self.assertIn(error, got)
            else:
                base = env.get("BASE", self.env["BASE"])
                self.assertIn("gorelease: sub (base=" + base + ",", got)
                if base == "v1.1.0":
                    self.assertIn("Added: added", got)
                self.assertIn("gorelease: new (base=" + ("none" if base == "v1.1.0" else base) + ",", got)
            self.assertEqual(self.git("diff"), "")
            return got

        check()
        check(API_VERSION="v1.2.0")

        def pin(target):
            self.invoke("go", "-C", "sub", "mod", "edit", f"-require={MODULE}@{target}")
            self.commit()

        pin("v1.2.0-rc.1")
        check(VERSION="v1.2.0-rc.1")
        check(VERSION="v1.2.0-rc.1", API_VERSION="v1.2.0-rc.1")
        pin("v1.2.0")
        check(BASE="v1.2.0")
        check(BASE="v1.2.0", API_VERSION="v1.2.0")
        self.write("api.go", stable + "const Next = 3\n")
        self.commit()
        self.assertIn("version=v1.3.1-api-check)", check(BASE="v1.2.0", API_VERSION="v1.3.0"))
        check("minor version is not incremented", BASE="v1.2.0", API_VERSION="v1.2.1")
        check("minor version is not incremented", VERSION="v1.1.1")
        check("must be lower than release version", VERSION="v1.0.9")
        self.git("tag", "v1.0.1")
        check("v1.0.1", BASE="v1.0.1")
        for file in ("api.go", "sub/api.go", "new/api.go"):
            self.write(file, "package fixture\n")
        self.commit()
        for expected, env in ((2, {}), (3, {"BASE": "v1.2.0"}), (2, {"API_VERSION": "v1.3.0"})):
            self.assertEqual(check("Kept: removed", **env).count("Kept: removed"), expected)
        self.git("restore", "--source=v1.2.0", "--", "api.go", "sub/api.go", "new/api.go")
        pin("v1.8.0")
        self.git("tag", "v1.8.0")
        for key in ("BASE", "VERSION"):
            self.env.pop(key)
        for args in (("api",), ("candidate", "--api")):
            self.assertIn("specify the stable BASE tag", self.cli(*args, code=None))
        self.write("sub/api.go", "package fixture\n")
        result = self.invoke("make", "api-check", code=None)
        self.assertIn("Kept: removed", result)
        makefile = (self.repo / "Makefile").read_text()
        target = fc.api_version(re.search(r"^VERSION\s*\?=\s*(\S+)", makefile, re.M)[1])
        self.assertIn(f"gorelease: sub (base=v1.8.0, version={target})", result)
        self.git("restore", "--", "sub/api.go")
        sub = self.repo / "sub"
        sub.rename(self.tmp / "removed")
        self.assertIn("published module missing: sub", self.invoke("make", "api-check", code=None))
        (self.tmp / "removed").rename(sub)
        self.invoke("go", "-C", "sub", "mod", "edit", f"-module={MODULE}/other")
        self.assertIn("module path mismatch: sub", self.invoke("make", "api-check", code=None))
        self.git("restore", "--", "sub/go.mod")
        self.assertEqual(self.git("diff"), "")


if __name__ == "__main__":
    unittest.main()
