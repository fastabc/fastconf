"""Read the repository's Go module inventory without loading dependencies."""

import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


def discover(root, *, ref=None, benchmarks=False):
    """Use exactly one Git tree (or the working copy) as the source of truth."""
    command = (["ls-tree", "-rz", "--name-only", ref] if ref else
               ["ls-files", "-z", "--cached", "--others", "--exclude-standard",
                "--", "go.mod", "**/go.mod"])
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


def edit(path, *flags):
    # Passing an explicit filename avoids loading the module graph; even Go
    # floor jobs must only parse, never select or download a newer toolchain.
    env = dict(os.environ, GOWORK="off", GOTOOLCHAIN="local", GOPROXY="off")
    return subprocess.check_output(["go", "mod", "edit", *flags, str(path)], env=env)


def manifest(path):
    record = json.loads(edit(path, "-json"))
    if not (record.get("Module") or {}).get("Path") or not record.get("Go"):
        raise SystemExit(f"missing module or go declaration: {path}")
    return record


def records(root):
    modules = {}
    for directory in discover(root):
        mod = manifest(root / directory / "go.mod")
        modules[directory] = {
            "path": mod["Module"]["Path"],
            "floor": mod["Go"],
            "requires": {r["Path"]: r["Version"] for r in (mod.get("Require") or [])},
        }
    for directory, mod in modules.items():
        if directory != "." and mod["path"] != modules["."]["path"] + "/" + directory:
            raise SystemExit(f"module path mismatch: {directory}: {mod['path']}")
    return modules


def api_bases(root, base):
    current = records(root)
    previous = set()
    if base != "none":
        ref = f"refs/tags/{base}"
        previous = set(discover(root, ref=ref))
        missing = sorted(previous.difference(current))
        if missing:
            raise SystemExit(f"published module missing: {', '.join(missing)}")
        with tempfile.TemporaryDirectory() as tmp:
            old = Path(tmp, "go.mod")
            for directory in sorted(previous):
                path = Path(directory, "go.mod")
                old.write_bytes(subprocess.check_output(
                    ["git", "show", f"{ref}:{path}"], cwd=root))
                expected = manifest(old)["Module"]["Path"]
                actual = current[directory]["path"]
                if actual != expected:
                    raise SystemExit(f"module path mismatch: {directory}: {actual} != {expected}")
    return [(d, base if d in previous else "none") for d in current]


def replacements(root):
    modules = records(root)
    paths = {m["path"]: d for d, m in modules.items()}
    return sorted({f"{path}@{version}={root}/{paths[path]}"
                   for m in modules.values() for path, version in m["requires"].items()
                   if path in paths})


def release_dirs(root, version):
    modules = records(root)
    prefix = modules["."]["path"]
    for directory, mod in modules.items():
        for path, pinned in mod["requires"].items():
            if (path == prefix or path.startswith(prefix + "/")) and pinned != version:
                raise SystemExit(f"{directory} requires {path} {pinned}; align it to {version} first")
    return modules


def go_version(value):
    match = re.match(r"(?:go)?(\d+)\.(\d+)(?:\.(\d+))?", value)
    if not match:
        raise SystemExit(f"cannot parse Go version: {value}")
    return tuple(int(part or 0) for part in match.groups())


def prepare(modules, version):
    # Fill only synthetic sums. Lower-floor jobs cannot load newer modules.
    paths = {mod["path"] for mod in modules.values()}
    env = json.loads(subprocess.check_output(["go", "env", "-json", "GOVERSION", "GOTOOLCHAIN"]))
    auto = env["GOTOOLCHAIN"].split("+")[-1] == "auto"
    for directory, mod in modules.items():
        candidates = [f"{path}@{pin}" for path, pin in mod["requires"].items()
                      if path in paths and pin == version]
        if not candidates:
            continue
        if not auto and go_version(mod["floor"]) > go_version(env["GOVERSION"]):
            print(f"check-candidate: skip {directory} (go {mod['floor']} > {env['GOVERSION']})")
            continue
        subprocess.run(["go", "mod", "download", *candidates],
                       cwd=directory, check=True)
