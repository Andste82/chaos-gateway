# Sourced by generate.sh (and later scripts of the release data, issue #179); not run on its own.
#
# rd_worktree TAG makes a detached git worktree of TAG at $work/src, after rd_init has set up $work (WORK, or a new
# temporary directory) and the trap that removes the worktree, prunes git's record of it and removes $work again
# unless KEEP is set. Nothing is ever committed in the worktree: it exists to run a release's own code. rd_put_generator
# GENERATOR puts the old side of a release (its generator and tests) into the worktree.
# shellcheck shell=sh

rd_init() {
	repo=$(git rev-parse --show-toplevel) || { echo "releasedata: this is not a git checkout" >&2; exit 1; }
	if [ -n "${WORK:-}" ]; then
		mkdir -p "$WORK"
		work=$(cd "$WORK" && pwd)
		if [ -n "$(ls -A "$work")" ]; then
			echo "releasedata: $work is not empty" >&2
			exit 1
		fi
	else
		work=$(mktemp -d "${TMPDIR:-/tmp}/releasedata.XXXXXX")
	fi
	trap rd_cleanup EXIT
	trap 'exit 130' INT TERM
}

rd_cleanup() {
	status=$?
	if [ -d "$work/src" ]; then
		git -C "$repo" worktree remove --force "$work/src" >/dev/null 2>&1 || true
	fi
	git -C "$repo" worktree prune >/dev/null 2>&1 || true
	if [ -z "${KEEP:-}" ]; then
		rm -rf "$work"
	else
		echo "releasedata: kept $work" >&2
	fi
	exit "$status"
}

# rd_check_tag TAG: a release tag (vMAJOR.MINOR.PATCH) that exists in this checkout.
rd_check_tag() {
	if ! printf '%s\n' "$1" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
		echo "releasedata: $1 is not a release tag (vMAJOR.MINOR.PATCH)" >&2
		exit 2
	fi
	if ! git rev-parse -q --verify "refs/tags/$1^{commit}" >/dev/null; then
		echo "releasedata: there is no tag $1 in this checkout (git fetch --tags)" >&2
		exit 1
	fi
}

rd_worktree() {
	git -C "$repo" worktree add --quiet --detach "$work/src" "$1" || { echo "releasedata: cannot make a worktree of $1" >&2; exit 1; }
}

# rd_put_generator GENERATOR puts the generator of a release (tools/releasedata/<tag>/releasedata_test.go) and the projection
# of this checkout into the worktree's internal/api, behind the build tag releasedata. A release from v1.1.0 on has release data
# tests of its own, every one named releasedata*_test.go (the reopen test, the projection, the downgrade test): they test that
# release against the data of the ones before it, are not what runs here, would define the projection twice, and use each
# other, so they all go first; one of them left behind does not compile without the others. The test
# TestTheReleaseDataTestsLeaveTheWorktreeTogether (tools/releasedata) checks that no other test file of internal/api needs them.
rd_put_generator() {
	rm -f "$work/src/internal/api/"releasedata*_test.go
	cp "$1" "$work/src/internal/api/zz_releasedata_test.go"
	{
		echo '//go:build releasedata'
		echo
		cat "$repo/internal/api/releasedata_projection_test.go"
	} >"$work/src/internal/api/zz_releasedata_projection_test.go"
}
