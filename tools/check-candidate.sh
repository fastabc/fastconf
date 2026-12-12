#!/usr/bin/env bash
# Validate candidate modules through the module protocol. All synthetic
# archives, downloaded modules and generated sums live in a disposable checkout.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'chmod -R u+w "$TMP"; rm -rf "$TMP"' EXIT
SOURCE_VERSION="${VERSION:-v1.8.0}"
if [[ "${1:-}" == --api ]]; then
  shift
  # Keep the published baseline distinct from local candidate archives. A
  # prerelease of the next patch preserves the major/minor compatibility rules
  # and permits checking VERSION against its own already-published release.
  check_version() {
    python3 - "$1" <<'PY'
import sys
version = sys.argv[1]
if "-" in version:
    print(version + ".api-check")
else:
    prefix, patch = version.rsplit(".", 1)
    print(f"{prefix}.{int(patch) + 1}-api-check")
PY
  }
  # Makefile/CI set API_VERSION explicitly; it must not name a published tag
  # either. Convert it independently because API and dependency targets differ.
  API_VERSION="$(check_version "${API_VERSION:-${VERSION:-v1.8.0}}")"
  VERSION="$(check_version "$SOURCE_VERSION")"
  : "${BASE:?Use make api-check or specify the stable BASE tag}"
  [[ "$BASE" != latest ]] || { echo "pin a stable BASE tag, not latest" >&2; exit 2; }
  export VERSION API_VERSION BASE
  [[ $# -gt 0 ]] || set -- bash tools/check-api.sh
else
  VERSION="$SOURCE_VERSION"
fi

python3 -B "$ROOT/tools/build-candidate-proxy.py" "$ROOT" "$TMP" "$VERSION" "$SOURCE_VERSION"

# Module discovery uses git ls-files; this index belongs only to the copy.
git -C "$TMP/checkout" init -q
git -C "$TMP/checkout" add --all
# Preserve the explicit baseline tree so API checks can distinguish a genuinely
# new module from a published module whose baseline failed to download.
if [[ -n "${BASE:-}" && "$BASE" != none && "$BASE" != latest ]]; then
  git -C "$TMP/checkout" fetch --quiet --no-tags --depth=1 "$ROOT" "refs/tags/$BASE:refs/tags/$BASE"
fi
export GOWORK=off
export GOMODCACHE="$TMP/modcache"
export GOPROXY="file://$TMP/proxy,${GOPROXY:-https://proxy.golang.org,direct}"
export GONOSUMDB=github.com/fastabc/fastconf
export GOPRIVATE=
export GONOPROXY=
echo "check-candidate: $VERSION from checkout; isolated proxy/cache; GOWORK=off"
# Tidy compares with the original metadata before any download preparation
# can fill unrelated sums. Only its explicit write mode updates the source tree.
if [[ "${1:-}" == --tidy || "${1:-}" == --tidy-check ]]; then
  MODE="${1#--}"
  shift
  (cd "$TMP/checkout" && python3 tools/tidy-candidate.py "$ROOT" "$TMP/modules.json" "$VERSION" "$MODE" "$@")
  exit
fi
python3 "$ROOT/tools/module_inventory.py" prepare "$TMP" "$VERSION"
# gorelease requires a clean VCS revision. Commit only this disposable copy,
# including its synthetic dependency sums; the source checkout is untouched.
git -C "$TMP/checkout" add --all
git -C "$TMP/checkout" -c user.name=Candidate -c user.email=candidate@example.invalid \
  -c core.hooksPath=/dev/null -c commit.gpgsign=false commit -qm candidate
cd "$TMP/checkout"
if [[ "$#" -gt 0 ]]; then
  "$@"
else
  bash tools/modules.sh test
fi
