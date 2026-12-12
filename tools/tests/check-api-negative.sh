#!/usr/bin/env bash
# Verify both removal diagnostics against the published baseline. Only the
# disposable checkout created by --api receives the mutations below.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
result="$(mktemp)"
trap 'rm -f "$result"' EXIT
if bash "$ROOT/tools/check-candidate.sh" --api bash -eu -s > "$result" 2>&1 <<'CANDIDATE'
python3 - <<'PY'
from pathlib import Path

for name, symbol in [("plan.go", "WithPlanHostname"),
                     ("integrations/cli/pflag/pflag.go", "FromChanged")]:
    path = Path(name)
    code = path.read_text()
    old = f"func {symbol}("
    if code.count(old) != 1:
        raise SystemExit(f"cannot remove {symbol} from {name}")
    path.write_text(code.replace(old, f"func hidden{symbol}("))
PY
git -c user.name=Candidate -c user.email=candidate@example.invalid \
  -c core.hooksPath=/dev/null -c commit.gpgsign=false commit -qam 'negative API fixtures'
exec bash tools/check-api.sh
CANDIDATE
then
  echo 'compatibility gate accepted removed exports' >&2; exit 1
fi
for symbol in WithPlanHostname FromChanged; do
  grep -E "$symbol: removed" "$result" || { cat "$result" >&2; exit 1; }
done
echo 'check-api-negative: removed root and satellite exports rejected'
