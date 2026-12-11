#!/usr/bin/env bash
# Create or update a GitHub release from built assets.
#
# Tag determination, in order:
#   1. tag push            -> $GITHUB_REF_NAME
#   2. workflow_dispatch   -> v$INPUT_VERSION (creates the tag at $GITHUB_SHA)
#   3. neither             -> artifacts-only build; print a notice and exit 0
#
# Usage: scripts/github-release.sh <asset>...
# Requires: gh (authenticated via GH_TOKEN in the environment).
set -euo pipefail

if [ "${GITHUB_REF_TYPE:-}" = "tag" ]; then
	TAG="$GITHUB_REF_NAME"
	TARGET_ARGS=()
elif [ -n "${INPUT_VERSION:-}" ]; then
	TAG="v${INPUT_VERSION#v}"
	TARGET_ARGS=(--target "${GITHUB_SHA:?GITHUB_SHA is required to create a tag from workflow_dispatch}")
else
	echo "no tag ref or version input; skipping GitHub release (artifacts only)"
	exit 0
fi

if [ "$#" -eq 0 ]; then
	echo "error: no assets given" >&2
	exit 1
fi

echo "release $TAG with $# asset(s)"

if gh release view "$TAG" >/dev/null 2>&1; then
	echo "release $TAG exists; uploading assets (clobber)"
	gh release upload "$TAG" "$@" --clobber
else
	echo "creating release $TAG"
	CREATE_ARGS=(--title "javaws-viewer $TAG" --generate-notes)
	case "$TAG" in
		*-*) CREATE_ARGS+=(--prerelease) ;;
	esac
	CREATE_ARGS+=("${TARGET_ARGS[@]}")
	gh release create "$TAG" "$@" "${CREATE_ARGS[@]}"
fi
