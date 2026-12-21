#!/usr/bin/env bash
# Rebuild go.work from every go.mod under core services wrappers examples.
#
# Module paths carry a /v2 suffix (core/v2, services/<svc>/v2, wrappers/v2).
# Modules pin each other at a version (v2.0.0 for the first release). In
# workspace mode every such pin must be replaced by the local tree, otherwise Go
# tries to fetch <module>@<version> from the remote. go.work accepts a
# version-specific replace for a workspace module, so one replace line is
# emitted per (module, pinned version). Committed go.mod files stay free of
# replace lines.
set -euo pipefail
REPOROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPOROOT"
BASE=github.com/AccelByte/accelbyte-go-sdk

mods=$(
	for d in core services wrappers examples; do
		if [ -d "$d" ]; then find "$d" -name go.mod; fi
	done | sort | sed 's#/go.mod$##'
)

(
	echo "go 1.24"
	echo ""
	echo "use ("
	for m in $mods; do printf '\t./%s\n' "$m"; done
	echo ")"
	for m in $mods; do
		mp="$m"
		case "$m" in examples*) ;; *) mp="$m/v2" ;; esac
		versions=$(grep -rhE "$BASE/$mp v[0-9]" --include=go.mod $mods 2>/dev/null \
			| grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+[^ ]*' | sort -u || true)
		for v in $versions; do
			echo ""
			echo "replace $BASE/$mp $v => ./$m"
		done
	done
) > go.work.tmp
mv go.work.tmp go.work
COUNT=$(grep -c '^	\./' go.work || true)
echo "go.work: $COUNT modules"
