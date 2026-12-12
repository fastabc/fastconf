#!/usr/bin/env bash
# Enforce the hot-read latency and allocation budgets without rounding.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOWORK=off
export GOFLAGS="${GOFLAGS:-} -mod=readonly"
MAX_NS_PER_OP="${MAX_NS_PER_OP-5}"
MAX_ALLOCS="${MAX_ALLOCS-0}"
BENCH_TIME="${BENCH_TIME:-1s}"
if [[ ! "$MAX_NS_PER_OP" =~ ^[0-9]+([.][0-9]+)?$ || ! "$MAX_ALLOCS" =~ ^[0-9]+$ ]]; then
  echo "bench-guard: invalid budget: ns/op=$MAX_NS_PER_OP, allocs=$MAX_ALLOCS" >&2
  exit 2
fi
out="$(go test -run '^$' -bench '^BenchmarkGet$' -benchmem -benchtime="$BENCH_TIME" . 2>&1)" || {
  status=$?
  printf '%s\n' "$out" >&2
  exit "$status"
}
printf '%s\n' "$out"
printf '%s\n' "$out" | awk -v max_ns="$MAX_NS_PER_OP" -v max_allocs="$MAX_ALLOCS" '
  $1 ~ /^BenchmarkGet(-[0-9]+)?$/ {
    ++seen
    ns = allocs = ""
    for (i = 2; i <= NF; i++) {
      if ($i == "ns/op") ns = $(i-1)
      if ($i == "allocs/op") allocs = $(i-1)
    }
    if (ns !~ /^[0-9]+([.][0-9]+)?$/ || allocs !~ /^[0-9]+$/) {
      print "bench-guard: missing or invalid benchmark metrics:", $0
      failed = 1
    } else if (ns + 0 > max_ns + 0 || allocs + 0 > max_allocs + 0) {
      printf "bench-guard: REGRESSION %s ns/op=%s (limit=%s), allocs=%s (limit=%s)\n", $1, ns, max_ns, allocs, max_allocs
      failed = 1
    }
  }
  END {
    if (!seen) print "bench-guard: missing BenchmarkGet result"
    if (!seen || failed) exit 1
    print "bench-guard: OK samples=" seen
  }'
