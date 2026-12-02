#!/bin/sh
# The release the upgrade test of the nightly job updates from (issue #179, plan D41): the newest published release, a tag
# vMAJOR.MINOR.PATCH without a pre-release part, that is on the history of the commit under test and is not that commit itself
# (on the tagged commit of a release, the upgrade from it would update a release to itself, so the release before it is taken).
# Release tags are on main (deploy/release-check.sh refuses a tag that is not), so a tag on the history is a published release.
#
#   tools/releasedata/previous-release.sh [COMMIT]     prints the version without the v (1.0.0), or nothing when there is none
#
# The checkout needs the tags (actions/checkout with fetch-depth: 0). Exit status: 0, also when there is no release; 2 usage.
set -eu

[ $# -le 1 ] || { echo "usage: previous-release.sh [COMMIT]" >&2; exit 2; }
head=$(git rev-parse --verify "${1:-HEAD}^{commit}") || exit 2

for tag in $(git tag --list 'v*' --merged "$head" --sort=-version:refname); do
	printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || continue # a pre-release or another tag
	[ "$(git rev-parse "$tag^{commit}")" != "$head" ] || continue            # the commit under test is this release
	echo "${tag#v}"
	exit 0
done
