#!/usr/bin/env python3
"""FastConf repository checks, isolated candidate runner, and CLI archive builder.

Read-only module discovery, release topology planning, tag status, and offline SDK
qualification are owned by fastrelease (tools/release-policy.json).
"""

import argparse
from contextlib import contextmanager, ExitStack
from decimal import Decimal
import difflib
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
from statistics import median
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
import zipfile

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_GOPROXY = "https://proxy.golang.org,direct"
GORELEASE = "golang.org/x/exp/cmd/gorelease@v0.0.0-20260908205506-85c1c2202aba"
GOVULNCHECK = "golang.org/x/vuln/cmd/govulncheck@v1.8.0"
VERSION_RE = re.compile(r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?")


def run(*cmd, **kwargs):
    return subprocess.run(cmd, check=True, text=True, **kwargs)


def output(*cmd):
    return run(*cmd, stdout=subprocess.PIPE).stdout.strip()


def goproxy():
    value = os.getenv("GOPROXY")
    if value:
        return value
    env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local")
    try:
        value = subprocess.check_output(["go", "env", "GOPROXY"], env=env, text=True).strip()
    except (OSError, subprocess.CalledProcessError):
        value = ""
    return value or DEFAULT_GOPROXY


@contextmanager
def environment(cwd, **changes):
    saved, previous = os.environ.copy(), Path.cwd()
    try:
        os.environ.update(changes)
        os.chdir(cwd)
        yield
    finally:
        os.chdir(previous)
        os.environ.clear()
        os.environ.update(saved)


def version(value=None):
    if value is None:
        value = os.environ.get("VERSION")
        if not value:
            line = re.search(r"^VERSION\s*\?=\s*(\S+)", (ROOT / "Makefile").read_text(), re.M)
            value = line[1] if line else ""
    match = VERSION_RE.fullmatch(value)
    if not match or any(re.fullmatch(r"0[0-9]+", p) for p in (match[1] or "").split(".")):
        raise ValueError(f"invalid release version: {value!r} (expected vX.Y.Z[-prerelease])")
    return value


def api_version(value):
    """Keep the API target distinct from published versions without changing its minor."""
    if "-" in version(value):
        return value + ".api-check"
    prefix, patch = value.rsplit(".", 1)
    return f"{prefix}.{int(patch) + 1}-api-check"


def discover(root, *, ref=None, benchmarks=False):
    """Use one Git tree (or the working copy) as the module manifest source."""
    command = (
        ["ls-tree", "-rz", "--name-only", ref]
        if ref
        else ["ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "go.mod", "**/go.mod"]
    )
    paths = subprocess.check_output(["git", *command], cwd=root).decode().split("\0")
    dirs = []
    for name in sorted(set(paths)):
        if Path(name).name != "go.mod" or (name.startswith("benchmarks/") and not benchmarks):
            continue
        if not ref and not (root / name).is_file():
            continue  # staged or unstaged deletion
        if not ref and (root / name).is_symlink():
            raise SystemExit(f"symlinked manifest: {name}")
        directory = str(Path(name).parent)
        if any(c.isspace() for c in directory):
            raise SystemExit(f"invalid module directory: {directory!r}")
        dirs.append(directory)
    if "." not in dirs:
        raise SystemExit(f"missing root go.mod in {ref or root}")
    return dirs


def mod_edit(path, *flags):
    env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off")
    return subprocess.check_output(["go", "mod", "edit", *flags, str(path)], env=env)


def mod_manifest(path):
    record = json.loads(mod_edit(path, "-json"))
    if not (record.get("Module") or {}).get("Path") or not record.get("Go"):
        raise SystemExit(f"missing module or go declaration: {path}")
    return record


def module_records(root):
    mods = {}
    for directory in discover(root):
        mod = mod_manifest(root / directory / "go.mod")
        mods[directory] = {
            "path": mod["Module"]["Path"],
            "floor": mod["Go"],
            "requires": {r["Path"]: r["Version"] for r in (mod.get("Require") or [])},
        }
    for directory, mod in mods.items():
        if directory != "." and mod["path"] != mods["."]["path"] + "/" + directory:
            raise SystemExit(f"module path mismatch: {directory}: {mod['path']}")
    return mods


def api_bases(root, base):
    current = module_records(root)
    previous = set()
    if base != "none":
        ref = f"refs/tags/{base}"
        previous = set(discover(root, ref=ref))
        missing = sorted(previous.difference(current))
        if missing:
            raise SystemExit(f"published module missing: {', '.join(missing)}")
        with TemporaryDirectory() as tmp:
            old = Path(tmp, "go.mod")
            for directory in sorted(previous):
                path = Path(directory, "go.mod")
                old.write_bytes(subprocess.check_output(["git", "show", f"{ref}:{path}"], cwd=root))
                expected = mod_manifest(old)["Module"]["Path"]
                actual = current[directory]["path"]
                if actual != expected:
                    raise SystemExit(f"module path mismatch: {directory}: {actual} != {expected}")
    return [(d, base if d in previous else "none") for d in current]


def workspace_replacements(root):
    mods = module_records(root)
    paths = {m["path"]: d for d, m in mods.items()}
    return sorted(
        {
            f"{path}@{ver}={root}/{paths[path]}"
            for m in mods.values()
            for path, ver in m["requires"].items()
            if path in paths
        }
    )


def go_version(value):
    match = re.match(r"(?:go)?(\d+)\.(\d+)(?:\.(\d+))?", value)
    if not match:
        raise SystemExit(f"cannot parse Go version: {value}")
    return tuple(int(part or 0) for part in match.groups())


def prepare_candidate_sums(mods, ver):
    paths = {mod["path"] for mod in mods.values()}
    env = json.loads(subprocess.check_output(["go", "env", "-json", "GOVERSION", "GOTOOLCHAIN"]))
    auto = env["GOTOOLCHAIN"].split("+")[-1] == "auto"
    for directory, mod in mods.items():
        candidates = [f"{path}@{pin}" for path, pin in mod["requires"].items() if path in paths and pin == ver]
        if not candidates:
            continue
        if not auto and go_version(mod["floor"]) > go_version(env["GOVERSION"]):
            print(f"check-candidate: skip {directory} (go {mod['floor']} > {env['GOVERSION']})")
            continue
        subprocess.run(["go", "mod", "download", *candidates], cwd=directory, check=True)


def modules(action="test", *args):
    root = Path.cwd()
    dirs = discover(root, benchmarks=action in ("lint", "tidy", "tidy-check"))
    command = ["go", "test", "-mod=readonly", "-race", "-count=1", "-timeout=5m", "./..."]
    if action == "lint":
        if "--" not in args or args[-1] == "--":
            raise ValueError("lint requires -- followed by a command")
        i = args.index("--")
        command = [*args[i + 1 :], "run", "--config", root / ".golangci.yml", "--timeout=5m", "./..."]
        args = args[:i]
    if action == "exec":
        if not args:
            raise ValueError("exec requires a command")
    else:
        for name in args:
            if name not in dirs:
                raise ValueError(f"unknown module: {name}")
    selected = args or dirs
    if action in ("tidy", "tidy-check"):
        return candidate(tidy=action, selected=selected)
    if action not in ("test", "lint", "exec", "workspace"):
        raise ValueError(f"unknown modules action: {action}")
    with ExitStack() as stack:
        if action in ("exec", "workspace"):
            tmp = Path(stack.enter_context(TemporaryDirectory()))
            run("go", "work", "init", *(root / d for d in dirs), cwd=tmp)
            stack.enter_context(environment(root, GOWORK=str(tmp / "go.work")))
            reps = workspace_replacements(root)
            if reps:
                run("go", "work", "edit", *("-replace=" + s for s in reps))
            if action == "exec":
                return run(*args)
        failed = False
        for name in selected:
            print(f"modules: {action} / {name}", flush=True)
            if subprocess.run(command, cwd=name).returncode:
                failed = True
        if failed:
            raise SystemExit(1)


def build_proxy(root, temp, ver, source_version):
    """Copy current source and serve just the exact candidate module versions."""
    with ExitStack() as stack:
        checkout = temp / "checkout"
        mods = module_records(root)
        nested = [m for m in mods if m != "."]
        candidate_sums = {(mod["path"], v) for mod in mods.values() for v in (ver, ver + "/go.mod")}
        files = (
            subprocess.check_output(
                [
                    "git",
                    "-C",
                    str(root),
                    "ls-files",
                    "--cached",
                    "--others",
                    "--exclude-standard",
                    "-z",
                    "--",
                    ".",
                    ":(exclude)docs/archive/**",
                ]
            )
            .decode()
            .split("\0")
        )

        def owner(name):
            return max((m for m in nested if name.startswith(m + "/")), key=len, default=".")

        archives = {}
        for name in sorted(set(files)):
            source = root / name
            if not name or not source.is_file() or source.is_symlink():
                continue
            target = checkout / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source, target)
            if name.startswith("benchmarks/"):
                continue
            module = owner(name)
            if source_version != ver and name == ("go.mod" if module == "." else module + "/go.mod"):
                pins = mods[module]["requires"]
                updates = [
                    path
                    for path, pin in pins.items()
                    if pin == source_version and (path, ver) in candidate_sums
                ]
                if updates:
                    mod_edit(target, *(f"-require={path}@{ver}" for path in updates))
                    pins.update(dict.fromkeys(updates, ver))
            if name == ("go.sum" if module == "." else module + "/go.sum"):
                target.write_text(
                    "".join(
                        line
                        for line in target.read_text().splitlines(keepends=True)
                        if tuple(line.split()[:2]) not in candidate_sums
                    )
                )
            path = mods[module]["path"]
            if path not in archives:
                proxy = temp / "proxy" / path / "@v"
                proxy.mkdir(parents=True)
                archive = stack.enter_context(
                    zipfile.ZipFile(proxy / (ver + ".zip"), "w", zipfile.ZIP_DEFLATED)
                )
                archives[path] = (archive, proxy, module)
            rel = name if module == "." else name[len(module) + 1 :]
            archives[path][0].write(target, path + "@" + ver + "/" + rel)
        for path, (archive, proxy, module) in archives.items():
            archive.close()
            shutil.copy2(checkout / module / "go.mod", proxy / (ver + ".mod"))
            (proxy / (ver + ".info")).write_text(
                json.dumps({"Version": ver, "Time": "2026-09-28T00:00:00Z"})
            )
    return mods


def read(path):
    return path.read_text() if path.exists() else ""


def merge_sums(original, updated, is_candidate):
    """Keep Go's order, replacing synthetic sums only with original hashes."""
    real = {tuple(line.split()[:2]): line for line in original.splitlines(keepends=True) if is_candidate(line)}
    out = []
    for line in updated.splitlines(keepends=True):
        if not is_candidate(line):
            out.append(line)
        elif tuple(line.split()[:2]) in real:
            out.append(real[tuple(line.split()[:2])])
    return "".join(out)


def tidy_modules(source, mods, ver, mode, selected):
    candidate_paths = {mod["path"] for mod in mods.values()}

    def is_candidate(line):
        fields = line.split()
        return len(fields) >= 2 and fields[0] in candidate_paths and fields[1] in (ver, ver + "/go.mod")

    def ordinary_sums(text):
        return "".join(line for line in text.splitlines(keepends=True) if not is_candidate(line))

    changes = []
    failed = False
    for module in selected:
        print(f"modules: {mode} / {module}", flush=True)
        if subprocess.run(["go", "mod", "tidy"], cwd=module).returncode:
            failed = True
            continue
        for name in ("go.mod", "go.sum"):
            relative = Path(module, name)
            original = read(source / relative)
            updated = read(relative)
            before = ordinary_sums(original) if name == "go.sum" else original
            after = ordinary_sums(updated) if name == "go.sum" else updated
            if before != after:
                if mode == "tidy-check":
                    sys.stdout.writelines(
                        difflib.unified_diff(
                            before.splitlines(keepends=True),
                            after.splitlines(keepends=True),
                            fromfile=str(relative),
                            tofile=str(relative) + " (tidy)",
                        )
                    )
                else:
                    if name == "go.sum":
                        after = merge_sums(original, updated, is_candidate)
                    changes.append((source / relative, after))
                failed = failed or mode == "tidy-check"
    if failed:
        print(f"Resolve errors above, then run make tidy VERSION={ver}.", file=sys.stderr)
        raise SystemExit(1)
    for path, content in changes:
        if content:
            path.write_text(content)
        elif path.exists():
            path.unlink()


def baseline():
    base = os.environ.get("BASE")
    if not base:
        raise ValueError("Use make api-check or specify the stable BASE tag")
    if base == "latest":
        raise ValueError("pin a stable BASE tag, not latest")
    return base if base == "none" else version(base)


def candidate(*args, tidy=None, selected=()):
    api = args[:1] == ("--api",)
    if api:
        args = args[1:]
    if args[:1] == ("--",):
        args = args[1:]
    source = version()
    target = api_version(source) if api else source
    base = baseline() if api else os.environ.get("BASE")
    with TemporaryDirectory() as location:
        temp = Path(location).resolve()
        checkout = temp / "checkout"
        records = build_proxy(ROOT, temp, target, source)
        run("git", "-C", checkout, "init", "-q")
        run("git", "-C", checkout, "add", "--all")
        if base and base not in ("none", "latest"):
            ref = "refs/tags/" + version(base)
            run("git", "-C", checkout, "fetch", "--quiet", "--no-tags", "--depth=1", ROOT, ref + ":" + ref)
        env = dict(
            VERSION=target,
            GOWORK="off",
            GOMODCACHE=str(temp / "modcache"),
            GOPROXY=(temp / "proxy").as_uri() + "," + goproxy(),
            GONOSUMDB=records["."]["path"],
            GOPRIVATE="",
            GONOPROXY="",
        )
        if api:
            env["API_VERSION"] = api_version(os.getenv("API_VERSION") or source)
        with environment(checkout, **env):
            print(f"check-candidate: {target} from checkout; isolated proxy/cache; GOWORK=off", flush=True)
            if tidy:
                return tidy_modules(ROOT, records, target, tidy, selected)
            prepare_candidate_sums(records, target)
            run("git", "add", "--all")
            run(
                "git",
                "-c",
                "user.name=Candidate",
                "-c",
                "user.email=candidate@example.invalid",
                "-c",
                "core.hooksPath=/dev/null",
                "-c",
                "commit.gpgsign=false",
                "commit",
                "-qm",
                "candidate",
            )
            if not args:
                return check_api() if api else modules("test")
            if args[0] in ("modules", "vuln"):
                return dispatch(*args)
            return run(*args)


def check_api():
    bases = api_bases(Path.cwd(), baseline())
    target = version(os.getenv("API_VERSION") or None)
    with TemporaryDirectory() as tmp:
        run("go", "install", GORELEASE, env=dict(os.environ, GOBIN=tmp))
        failed = []
        for name, base in bases:
            print(f"gorelease: {name} (base={base}, version={target})", flush=True)
            result = subprocess.run(
                [Path(tmp) / "gorelease", "-base=" + base, "-version=" + target],
                cwd=name,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
            print(result.stdout, end="", flush=True)
            if result.returncode:
                failed.append(name)
        if failed:
            raise SystemExit("API check failed: " + ", ".join(failed))


def vuln():
    dirs = discover(Path.cwd())
    with TemporaryDirectory() as tmp:
        run("go", "install", GOVULNCHECK, env=dict(os.environ, GOBIN=tmp))
        scanner = Path(tmp) / "govulncheck"
        run(scanner, "-version")
        failed = False
        for name in dirs:
            print(f"check-vulnerabilities: independent / {name}", flush=True)
            result = subprocess.run(
                [scanner, "-show", "verbose", "./..."],
                cwd=name,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=True,
            )
            print(result.stdout, end="", flush=True)
            if result.returncode:
                failed = True
                if "from the Go standard library" in result.stdout:
                    print(
                        "check-vulnerabilities: ensure Go toolchain is updated to latest patch release",
                        file=sys.stderr,
                    )
        if failed:
            raise SystemExit(1)


def repo(action, *args):
    if action == "fmt":
        names = (
            subprocess.check_output(
                ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go"]
            )
            .decode()
            .split("\0")
        )
        sources = [name for name in names if name and Path(name).is_file()]
        if not sources:
            return
        dirty = output("gofmt", "-l", *sources)
        if dirty:
            raise SystemExit("Files need gofmt:\n" + dirty)
        if args:
            run(*args, "fmt", "--config", ROOT / ".golangci.yml", "--diff", *sources)
    elif action == "deps":
        run("go", "run", "tools/check-imports.go", input=json.dumps(module_records(ROOT)))
        for package in ("internal/coalesce", "integrations/log/slogbridge"):
            deps = output(
                "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./" + package
            )
            prefix = "github.com/fastabc/fastconf/" + package
            unexpected = [s for s in deps.splitlines() if s != prefix and not s.startswith(prefix + "/")]
            if unexpected:
                raise SystemExit(
                    f"{package} must use only the standard library and internal helpers: {unexpected}"
                )
    else:
        raise ValueError("expected repo deps|fmt")


def bench_guard():
    ns, allocs = os.getenv("MAX_NS_PER_OP", "5"), os.getenv("MAX_ALLOCS", "0")
    valid = lambda n, a: re.fullmatch(r"[0-9]+(?:\.[0-9]+)?", n) and re.fullmatch(r"[0-9]+", a)
    if not valid(ns, allocs):
        raise ValueError(f"bench-guard: invalid budget: ns/op={ns}, allocs={allocs}")
    bench_time = os.getenv("BENCH_TIME") or "1s"
    result = subprocess.run(
        ["go", "test", "-run", "^$", "-bench", "^BenchmarkGet$", "-benchmem", "-benchtime=" + bench_time, "."],
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    )
    print(result.stdout, end="")
    result.check_returncode()
    samples = []
    for line in result.stdout.splitlines():
        parts = line.split()
        if not parts or not re.fullmatch(r"BenchmarkGet(?:-[0-9]+)?", parts[0]):
            continue
        fields = dict(zip(parts[1:], parts))
        n, a = fields.get("ns/op", ""), fields.get("allocs/op", "")
        if not valid(n, a):
            raise SystemExit(f"bench-guard: missing or invalid benchmark metrics: {line}")
        if Decimal(n) > Decimal(ns) or int(a) > int(allocs):
            raise SystemExit(f"bench-guard: REGRESSION ns/op={n} (limit={ns}), allocs={a} (limit={allocs})")
        samples.append(Decimal(n))
    if not samples:
        raise SystemExit("bench-guard: missing BenchmarkGet result")
    print(f"bench-guard: OK samples={len(samples)} median={median(samples)} ns/op")


def checksum(path):
    digest = hashlib.sha256()
    with path.open("rb") as data:
        while chunk := data.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def dist(action, *targets):
    destination = Path("dist")
    manifest = destination / "SHA256SUMS"
    if action == "verify":
        lines = manifest.read_text().splitlines()
        if not lines or targets:
            raise ValueError("expected a non-empty manifest and no arguments")
        for line in lines:
            digest, _, name = line.partition("  ")
            if not name or Path(name).name != name or checksum(destination / name) != digest:
                raise SystemExit(f"checksum mismatch: {name}")
            print(f"{name}: OK")
        return
    if not targets or (action != "checksums" and (action not in ("build", "archive") or len(targets) != 1)):
        raise ValueError("dist build|archive TARGET | checksums TARGET... | verify")
    ver = version()
    sums = []
    for target in targets:
        match = re.fullmatch(r"(fastconfctl|fastconfd|fastconfgen)-([a-z0-9]+)-([a-z0-9_]+)", target)
        if not match:
            raise ValueError(f"invalid target: {target}")
        binary, system, arch = match.groups()
        ext, archive = (".exe", ".zip") if system == "windows" else ("", ".tar.gz")
        exe = ROOT / "build" / (target + ext)
        name = f"{binary}_{ver}_{system}_{arch}"
        path = destination / (name + archive)
        if action == "build":
            exe.parent.mkdir(exist_ok=True)
            run(
                "go",
                "build",
                "-trimpath",
                "-ldflags",
                f"-s -w -X main.version={ver}",
                "-o",
                exe,
                ".",
                cwd=ROOT / "cmd" / binary,
                env=dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=arch),
            )
        elif action == "archive":
            destination.mkdir(exist_ok=True)
            files = [(exe, binary + ext), ("LICENSE", "LICENSE"), ("README.md", "README.md")]
            with TemporaryDirectory(dir=destination) as stage:
                staged = Path(stage) / path.name
                if archive == ".zip":
                    with zipfile.ZipFile(staged, "w", zipfile.ZIP_DEFLATED) as bundle:
                        for src, filename in files:
                            bundle.write(src, name + "/" + filename)
                else:
                    with tarfile.open(staged, "w:gz") as bundle:
                        for src, filename in files:
                            bundle.add(src, arcname=name + "/" + filename)
                staged.replace(path)
        else:
            sums.append(f"{checksum(path)}  {path.name}\n")
    if sums:
        manifest.write_text("".join(sorted(sums)))


def release_notes(changelog, ver):
    headings = list(re.finditer(r"^## \[([^\]\n]+)\][^\n]*$", changelog, re.MULTILINE))
    matches = [i for i, heading in enumerate(headings) if heading[1] == ver]
    if ver == "Unreleased" or len(matches) != 1:
        raise ValueError(f"expected exactly one changelog section for {ver}")
    index = matches[0]
    end = headings[index + 1].start() if index + 1 < len(headings) else len(changelog)
    notes_body = changelog[headings[index].end() : end].strip()
    if not notes_body:
        raise ValueError(f"empty changelog section for {ver}")
    return notes_body + "\n"


def notes(*args):
    parser = argparse.ArgumentParser(prog="fc.py release-notes")
    parser.add_argument("version")
    parser.add_argument("--changelog", type=Path, default=ROOT / "CHANGELOG.md")
    opts = parser.parse_args(args)
    print(release_notes(opts.changelog.read_text(encoding="utf-8"), opts.version), end="")


COMMANDS = {
    "modules": modules,
    "candidate": candidate,
    "vuln": vuln,
    "repo": repo,
    "bench-guard": bench_guard,
    "dist": dist,
    "release-notes": notes,
}


def dispatch(command, *args):
    fn = COMMANDS[command]
    if fn in (vuln, bench_guard, repo, dist):
        os.environ["GOFLAGS"] = (os.getenv("GOFLAGS", "") + " -mod=readonly").strip()
    if command in ("vuln", "bench-guard") and args:
        raise ValueError(f"{command} takes no arguments")
    if command in ("repo", "dist") and not args:
        raise ValueError(f"missing arguments for {command}")
    return fn(*args)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=COMMANDS)
    parser.add_argument("args", nargs=argparse.REMAINDER)
    options = parser.parse_args()
    os.chdir(ROOT)
    os.environ["GOWORK"] = "off"
    try:
        dispatch(options.command, *options.args)
    except ValueError as error:
        parser.error(str(error))
    except OSError as error:
        raise SystemExit(str(error)) from error
    except subprocess.CalledProcessError as error:
        raise SystemExit(error.returncode) from error


if __name__ == "__main__":
    main()
