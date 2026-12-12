#!/usr/bin/env bash
# Check each module as a consumer using the upstream gorelease implementation.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${API_VERSION:-${VERSION:-v1.8.0}}"
: "${BASE:?Use make api-check or specify the stable BASE tag}"
# Validate the entire baseline before running gorelease, including modules
# absent from the checkout. Only an explicit reset or a new module uses none.
inventory="$(python3 "$ROOT/tools/module_inventory.py" api "$BASE")"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
GOBIN="$TMP" GOWORK=off go install golang.org/x/exp/cmd/gorelease@v0.0.0-20260908205506-85c1c2202aba
FAIL=0
while IFS=$'\t' read -r module module_base; do
  echo "gorelease: $module (base=$module_base, version=$VERSION)"
  (cd "$ROOT/$module" && GOWORK=off "$TMP/gorelease" "-base=$module_base" "-version=$VERSION") || FAIL=1
done <<< "$inventory"
exit "$FAIL"
