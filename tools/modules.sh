#!/usr/bin/env bash
# Discover modules from go.mod; no second inventory or personal workspace.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
COMMAND="${1:-list}"
[[ $# == 0 ]] || shift
# Capture discovery before iterating; process substitutions hide failures.
inventory="$ROOT/tools/module_inventory.py"
case "$COMMAND" in
  list|matrix) exec python3 "$inventory" "$COMMAND" ;;
  lint|tidy|tidy-check) mode=list-all ;;
  *) mode=list ;;
esac
directories="$(python3 "$inventory" "$mode")"
MODULES=()
while IFS= read -r module; do MODULES+=("$module"); done <<< "$directories"
case "$COMMAND" in
  test|workspace|tidy|tidy-check|lint) ;;
  exec) [[ $# -gt 0 ]] || { echo "exec requires a command" >&2; exit 2; } ;;
  *) echo "usage: $0 list|matrix|test|workspace|tidy|tidy-check [module ...]|lint [module ...] -- command ...|exec command ..." >&2; exit 2 ;;
esac
SELECTED=("${MODULES[@]}")
LINTER=()
if [[ "$COMMAND" == lint ]]; then
  requested=()
  while [[ $# -gt 0 && "$1" != -- ]]; do requested+=("$1"); shift; done
  [[ $# -gt 1 ]] || { echo "lint requires -- followed by a command" >&2; exit 2; }
  shift
  LINTER=("$@")
  if [[ ${#requested[@]} -gt 0 ]]; then SELECTED=("${requested[@]}"); fi
elif [[ "$COMMAND" != exec && $# -gt 0 ]]; then
  SELECTED=("$@")
fi
for module in "${SELECTED[@]}"; do
  if ! printf '%s\n' "${MODULES[@]}" | grep -Fxq -- "$module"; then
    echo "unknown module: $module" >&2; exit 2
  fi
done
export GOWORK=off
if [[ "$COMMAND" == tidy || "$COMMAND" == tidy-check ]]; then
  exec bash "$ROOT/tools/check-candidate.sh" "--$COMMAND" "${SELECTED[@]}"
fi
if [[ "$COMMAND" == workspace || "$COMMAND" == exec ]]; then
  TMP="$(mktemp -d)"
  trap 'rm -rf "$TMP"' EXIT
  PATHS=()
  for module in "${MODULES[@]}"; do PATHS+=("$ROOT/$module"); done
  (cd "$TMP" && go work init "${PATHS[@]}")
  export GOWORK="$TMP/go.work"
  REPLACES=()
  replacements="$(python3 "$inventory" replacements)"
  while IFS= read -r replacement; do
    [[ -z "$replacement" ]] || REPLACES+=("-replace=$replacement")
  done <<< "$replacements"
  if [[ ${#REPLACES[@]} -gt 0 ]]; then go work edit "${REPLACES[@]}"; fi
fi
if [[ "$COMMAND" == exec ]]; then
  "$@"
  exit
fi
FAIL=0
for module in "${SELECTED[@]}"; do
  echo "modules: $COMMAND / $module"
  if [[ "$COMMAND" == lint ]]; then
    (cd "$ROOT/$module" && "${LINTER[@]}" run --config "$ROOT/.golangci.yml" --timeout=5m ./...) || FAIL=1
  else
    (cd "$ROOT/$module" && go test -mod=readonly -race -count=1 -timeout=5m ./...) || FAIL=1
  fi
done
exit "$FAIL"
