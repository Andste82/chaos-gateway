#!/bin/sh
# Check of a release tag before the image workflow publishes anything (M30, docs/release.md).
#
#   deploy/release-check.sh v1.2.3                in a checkout whose HEAD is the commit the tag points to
#   deploy/release-check.sh --is-newest v1.2.3    whether the tag is the highest release version (only that one gets :latest)
#
# A tag that gets an image on ghcr.io and a GitHub release must be
#   - a version: vMAJOR.MINOR.PATCH, with an optional pre-release part (v1.0.0-rc.1), no build metadata,
#   - on the history of the branch main (`origin/main`, or `main` in a checkout that has no remote): a tag on a commit of a side branch
#     or of a fork would publish what was never reviewed or tested on main.
# A release (no pre-release part) should have its notes in docs/release-notes/<tag>.md; without the file the notes are generated from the
# commits, which is said as a warning. In a checkout that has the release data (tools/releasedata, issue #179, plan D41), a release also
# needs
#   - the record of its stored schemas, internal/api/testdata/releases/stored-schemas/<tag>.json, made from this very commit: its
#     openapi_sha256 is the sha256 of api/openapi.yaml and its store_schema_version is the SchemaVersion of internal/store/store.go
#     (`go run ./tools/releasedata record <tag>`, docs/release.md). The test of the stored schemas compares every later change with it;
#   - the release data of the release below it (the highest release tag on main that is lower), internal/api/testdata/releases/<prev>/,
#     which the upgrade test opens: without it, nothing tests that this release reads what the one before wrote. The first release
#     needs none.
#
# --is-newest is for the tag of a release that may be published: a hotfix on an older line (v1.0.1 after v1.1.0) must not move :latest
# back, and a pre-release is never the newest. The newest is the highest version, compared by its numbers (sort -V), of the release tags
# `vMAJOR.MINOR.PATCH` that are on main, with the tag itself.
#
# Exit status: 0 the tag may be published (--is-newest: it is the newest release), 1 it may not (--is-newest: it is not; the reason is
# on standard error), 2 usage.
set -eu

newest=""
if [ "${1:-}" = "--is-newest" ]; then
	newest=1
	shift
fi
[ $# -eq 1 ] || { echo "usage: release-check.sh [--is-newest] TAG" >&2; exit 2; }
tag=$1

if ! printf '%s\n' "$tag" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'; then
	echo "release-check: $tag is not a version tag (vMAJOR.MINOR.PATCH, optionally -rc.1)" >&2
	exit 1
fi

head=$(git rev-parse HEAD) || { echo "release-check: this is not a git checkout" >&2; exit 1; }
main=""
for ref in refs/remotes/origin/main refs/heads/main; do
	if git rev-parse --verify --quiet "$ref" >/dev/null; then
		main=$ref
		break
	fi
done
[ -n "$main" ] || { echo "release-check: the checkout has no branch main to compare with (fetch the whole history: fetch-depth 0)" >&2; exit 1; }

if [ -n "$newest" ]; then
	case "$tag" in
	*-*)
		echo "release-check: $tag is a pre-release, never the newest release" >&2
		exit 1
		;;
	esac
	highest=$( (git tag --merged "$main" --list 'v*'; echo "$tag") | grep -E '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' | sort -V | tail -n 1)
	if [ "$highest" != "$tag" ]; then
		echo "release-check: $tag is not the newest release, $highest is" >&2
		exit 1
	fi
	echo "release-check: $tag is the newest release"
	exit 0
fi

if ! git merge-base --is-ancestor "$head" "$main"; then
	echo "release-check: $tag points to $head, which is not on main: merge the change first and tag the merge" >&2
	exit 1
fi

case "$tag" in
*-*) ;;
*)
	if [ ! -f "docs/release-notes/$tag.md" ]; then
		echo "release-check: warning: docs/release-notes/$tag.md does not exist, the notes of the release are generated from the commits" >&2
	fi
	if [ -d tools/releasedata ]; then
		record="internal/api/testdata/releases/stored-schemas/$tag.json"
		fix="go run ./tools/releasedata record $tag, merge it and tag the merge (docs/release.md)"
		if [ ! -f "$record" ]; then
			echo "release-check: the record of the stored schemas of $tag ($record) is missing: $fix" >&2
			exit 1
		fi
		spec=$(sha256sum api/openapi.yaml 2>/dev/null | cut -d ' ' -f 1)
		version=$(sed -n 's/^const SchemaVersion = \([0-9][0-9]*\)$/\1/p' internal/store/store.go 2>/dev/null)
		recorded_spec=$(sed -n 's/^ *"openapi_sha256": *"\([0-9a-f]*\)".*/\1/p' "$record")
		recorded_version=$(sed -n 's/^ *"store_schema_version": *\([0-9][0-9]*\).*/\1/p' "$record")
		if [ -z "$spec" ] || [ "$recorded_spec" != "$spec" ] || [ -z "$version" ] || [ "$recorded_version" != "$version" ]; then
			echo "release-check: the record of the stored schemas of $tag ($record) is not of this commit: it names api/openapi.yaml ${recorded_spec:-?} and store schema version ${recorded_version:-?}, the commit has ${spec:-?} and ${version:-?}: $fix" >&2
			exit 1
		fi
		prev=$( (git tag --merged "$main" --list 'v*'; echo "$tag") | grep -E '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' | sort -uV |
			awk -v tag="$tag" '$0 == tag { print prev; exit } { prev = $0 }')
		if [ -n "$prev" ] && [ ! -f "internal/api/testdata/releases/$prev/manifest.json" ]; then
			echo "release-check: the release data of $prev, the release before $tag, is missing (internal/api/testdata/releases/$prev): write it with tools/releasedata/generate.sh $prev, merge it and tag the merge (docs/release.md)" >&2
			exit 1
		fi
	fi
	;;
esac
echo "release-check: $tag is a version tag on main"
