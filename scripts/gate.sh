#!/usr/bin/env bash
# Per-module build + vet gate. Output is deliberately tiny: one line per module.
# Usage: scripts/gate.sh [module-dir ...]   (no args = every module)
set -uo pipefail
cd "$(dirname "$0")/.."

if [ "$#" -gt 0 ]; then
	dirs=("$@")
else
	dirs=()
	while IFS= read -r line; do
		dirs+=("$line")
	done < <(
		for d in core services wrappers examples; do
			if [ -d "$d" ]; then find "$d" -name go.mod; fi
		done | sort | sed 's#/go.mod$##'
	)
fi

if [ "${#dirs[@]}" -eq 0 ]; then
	echo "gate: no modules found"
	exit 1
fi

total=0
fails=0
for dir in "${dirs[@]}"; do
	total=$((total + 1))
	if out=$(cd "$dir" && go build ./... 2>&1 && go vet ./... 2>&1); then
		echo "PASS $dir"
	else
		fails=$((fails + 1))
		line=$(echo "$out" | grep -m1 -E '\.go:[0-9]+|cannot |no required module|undefined|imports ' || echo "$out" | head -1)
		echo "FAIL $dir: $line"
	fi
done
echo "gate: $((total - fails))/$total passed"
[ "$fails" -eq 0 ]
