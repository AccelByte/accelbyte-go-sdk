#!/usr/bin/env bash
# Enforce the module import rules. Run from anywhere.
#   core        imports nothing from services, wrappers, examples
#   services/X  imports only core and its own tree
#   wrappers/X  imports core and any services/*; never examples or another wrappers/Y
set -euo pipefail
cd "$(dirname "$0")/.."
BASE=github.com/AccelByte/accelbyte-go-sdk
fail=0

report() { # <dir> <hits>
	if [ -n "$2" ]; then
		echo "VIOLATION in $1:"
		echo "$2"
		fail=1
	fi
}

# imports of sibling module trees in <dir>, excluding allowed prefix regex $2
sibling_imports() { # <dir> <allowed-regex-or-empty>
	local hits
	hits=$(grep -rEn --include=*.go "\"$BASE/(services|wrappers|examples)[/\"]" "$1" 2>/dev/null || true)
	if [ -n "$2" ] && [ -n "$hits" ]; then
		hits=$(echo "$hits" | grep -Ev "\"$BASE/$2" || true)
	fi
	echo "$hits"
}

report core "$(sibling_imports core '')"

for d in services/*/; do
	[ -d "$d" ] || continue
	svc=$(basename "$d")
	report "services/$svc" "$(sibling_imports "services/$svc" "services/$svc[/\"]")"
done

# wrappers is ONE module; every wrappers/<pkg> may import core and any
# services/<svc>, but never examples and never another wrapper package (wrappers/internal
# holds the helpers they share).
for d in wrappers/*/; do
	[ -d "$d" ] || continue
	w=$(basename "$d")
	hits=$(grep -rEn --include=*.go "\"$BASE/(examples|wrappers/v2/[a-z0-9_]+)[/\"]" "wrappers/$w" 2>/dev/null \
		| grep -Ev "\"$BASE/wrappers/v2/($w|internal)[/\"]" || true)
	report "wrappers/$w" "$hits"
done

if [ "$fail" -eq 0 ]; then echo "check-modules: OK"; fi
exit "$fail"
