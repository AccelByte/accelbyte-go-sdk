#!/usr/bin/env bash
# Usage: scripts/tag-module.sh <core|services/<svc>|wrappers> <vX.Y.Z> [--dry-run]
#
# Pins the new version of <module-dir> in every other module's go.mod that
# requires it, commits that, and creates the tag <module-dir>/<version>.
#
# Release order: tag core first, push, run `go mod tidy` in each service (it can
# now resolve core from the remote), then tag services (this pins them in
# wrappers and examples), then wrappers.
set -euo pipefail
cd "$(dirname "$0")/.."
BASE=github.com/AccelByte/accelbyte-go-sdk

dir="${1:?module dir required, e.g. core or services/iam}"
ver="${2:?version required, e.g. v0.1.0}"
dry="${3:-}"

[ -f "$dir/go.mod" ] || { echo "no go.mod in $dir" >&2; exit 1; }
[[ "$ver" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "version must look like v1.2.3" >&2; exit 1; }
[ -z "$(git status --porcelain)" ] || { echo "working tree is dirty" >&2; exit 1; }

tag="$dir/$ver"
if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
	echo "tag $tag exists" >&2
	exit 1
fi

# Every other module whose go.mod requires this module.
dependents=$(
	for d in core services wrappers examples; do
		if [ -d "$d" ]; then find "$d" -name go.mod; fi
	done | sort | while read -r gomod; do
		[ "$(dirname "$gomod")" = "$dir" ] && continue
		if grep -qF "$BASE/$dir/v2 v" "$gomod"; then echo "$gomod"; fi
	done
)

for gomod in $dependents; do
	echo "pin $dir $ver in $gomod"
	if [ "$dry" != "--dry-run" ]; then
		(cd "$(dirname "$gomod")" && GOWORK=off go mod edit -require="$BASE/$dir/v2@$ver")
	fi
done

if [ "$dry" = "--dry-run" ]; then
	echo "would create tag $tag"
	exit 0
fi

if [ -n "$(git status --porcelain)" ]; then
	git add -u
	git commit -m "chore: pin $dir $ver in dependent modules"
fi
git tag "$tag"
scripts/gen-go-work.sh >/dev/null
echo "created tag $tag (push with: git push origin $tag); go.work regenerated"
