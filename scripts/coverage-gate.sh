#!/usr/bin/env bash
# Coverage gate for CI.
#
# The review that added this found CI ran vet/build/smoke but never `go test`,
# so a red test suite could ship. The thresholds below are floors, not goals:
# they are set slightly under the measured values so an ordinary change does
# not trip them, while a package losing a meaningful amount of coverage does.
set -euo pipefail

profile="$(mktemp)"
trap 'rm -f "$profile"' EXIT

out="$(go test -count=1 -coverprofile="$profile" ./... 2>&1)"
printf '%s\n' "$out" | grep -v '^ok' || true

fail=0
check() {
	local pkg="$1" min="$2" pct
	pct="$(printf '%s\n' "$out" | grep -F "/$pkg" | sed -n 's/.*coverage: \([0-9.]*\)%.*/\1/p' || true)"
	if [ -z "$pct" ]; then
		echo "coverage gate: no coverage line for $pkg" >&2
		fail=1
		return
	fi
	awk -v p="$pct" -v m="$min" -v n="$pkg" 'BEGIN {
		printf "  %-24s %6.1f%% (min %.1f%%)\n", n, p, m
		if (p + 0 < m + 0) exit 1
	}' || fail=1
}

echo "coverage gate:"
check internal/report 18
check internal/reader 46
check internal/status 90
check internal/share 60
check internal/budget 17
check internal/integration 24

total="$(go tool cover -func="$profile" | tail -1 | sed -n 's/.*[[:space:]]\([0-9.]*\)%$/\1/p')"
if [ -z "$total" ]; then
	echo "coverage gate: could not read total coverage" >&2
	exit 1
fi
printf '  %-24s %6.1f%% (min %.1f%%)\n' "total" "$total" 40
awk -v p="$total" 'BEGIN { exit (p + 0 < 40) }' || fail=1

if [ "$fail" -ne 0 ]; then
	echo "coverage gate: FAILED" >&2
	exit 1
fi
echo "coverage gate: ok"
