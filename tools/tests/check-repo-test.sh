#!/usr/bin/env bash
# Formatting checks must handle file moves before staging and inspect new files.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/repo/tools"
cp "$ROOT/tools/check-repo.sh" "$ROOT/tools/check-doc-links.py" "$ROOT/tools/modules.sh" "$TMP/repo/tools/"
cd "$TMP/repo"
git init -q
printf 'package example\n' > old.go
git add old.go
rm old.go
bash tools/check-repo.sh fmt
mkdir 'new package'
printf 'package example\nfunc value()int{return 1}\n' > 'new package/new.go'
if bash tools/check-repo.sh fmt > "$TMP/output" 2>&1; then
  echo 'format check missed an untracked source' >&2
  exit 1
fi
grep -Fq 'new package/new.go' "$TMP/output"
gofmt -w 'new package/new.go'
bash tools/check-repo.sh fmt

# Formatter arguments must preserve file names and propagate check failures.
cat > "$TMP/formatter stub" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == fmt && "$2" == --config && "$4" == --diff ]]
[[ $# == 5 && "$5" == 'new package/new.go' ]]
exit "${FORMAT_STATUS:-0}"
STUB
bash tools/check-repo.sh fmt bash "$TMP/formatter stub"
if FORMAT_STATUS=1 bash tools/check-repo.sh fmt bash "$TMP/formatter stub"; then
  echo 'format check swallowed formatter failure' >&2
  exit 1
fi
printf '[source](new%%20package/new.go)\n' > README.md
bash tools/check-repo.sh docs
printf '[broken](missing.md)\n' >> README.md
if bash tools/check-repo.sh docs > "$TMP/output" 2>&1; then
  echo 'doc check missed a local file link' >&2
  exit 1
fi
grep -Fq 'README.md: missing missing.md' "$TMP/output"
# Docs and strings are not dependencies. Only Go imports cross boundaries.
cp "$ROOT/tools/module_inventory.py" "$ROOT/tools/check-imports.go" tools/
mkdir -p child internal/coalesce integrations/log/slogbridge
printf 'module github.com/fastabc/fastconf\n\ngo 1.24.0\n' > go.mod
printf 'module github.com/fastabc/fastconf/child\n\ngo 1.24.0\n' > child/go.mod
printf 'package coalesce\n' > internal/coalesce/coalesce.go
printf 'package slogbridge\n' > integrations/log/slogbridge/slogbridge.go
printf 'package child\nimport _ "github.com/fastabc/fastconf/internal/scan"\n' > child/child.go
git add go.mod child
if bash tools/check-repo.sh deps > "$TMP/output" 2>&1; then
  echo 'deps check missed cross-module internal import' >&2; exit 1
fi
grep -Fq 'github.com/fastabc/fastconf/internal/scan' "$TMP/output"
printf 'package child\nimport _ "github.com/fastabc/fastconf/child/internal/local"\n' > child/child.go
bash tools/check-repo.sh deps
printf 'package child\nimport _ "github.com/fastabc/fastconf/internal/scan"\n' > child/untracked.go
if bash tools/check-repo.sh deps > "$TMP/output" 2>&1; then
  echo 'deps check missed an untracked cross-module internal import' >&2; exit 1
fi
grep -Fq 'github.com/fastabc/fastconf/internal/scan' "$TMP/output"
cat > child/untracked.go <<'GO'
package child
// import "github.com/fastabc/fastconf/internal/scan"
const text = "github.com/fastabc/fastconf/internal/scan"
GO
printf '"github.com/fastabc/fastconf/internal/scan"\n' > child/README.md
printf 'package child\nimport _ "github.com/fastabc/fastconf/internal/testonly"\n' > child/child_test.go
mkdir -p benchmarks/compare child/nested
printf 'package compare\nimport _ "github.com/fastabc/fastconf/internal/bench"\n' > benchmarks/compare/main.go
printf 'module github.com/fastabc/fastconf/child/nested\n\ngo 1.24.0\n' > child/nested/go.mod
printf 'package nested\nimport alias "github.com/fastabc/fastconf/child/nested/internal/pkg"\n' > child/nested/file.go
bash tools/check-repo.sh deps
expect_deps_failure() {
  if bash tools/check-repo.sh deps > "$TMP/output" 2>&1 || ! grep -Fq "$1" "$TMP/output"; then
    cat "$TMP/output" >&2; echo "missed $1" >&2; exit 1
  fi
}
cat > child/platform_windows.go <<'GO'
//go:build windows

package child
import alias `github.com/fastabc/fastconf/internal/platform`
GO
expect_deps_failure 'internal/platform'
printf 'package child\nimport _ "github.com/fastabc/fastconf/child/nested/internal/pkg"\n' > child/platform_windows.go
expect_deps_failure 'nested/internal/pkg'
printf 'package child\nimport (\n' > child/platform_windows.go
expect_deps_failure 'platform_windows.go'
git add child/platform_windows.go
rm child/platform_windows.go
bash tools/check-repo.sh deps
echo 'check-repo: OK'
