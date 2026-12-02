#!/bin/sh
# Writes the release data of a release (issue #179, docs/development.md "Upgrades and schema versions").
#
#   tools/releasedata/generate.sh [--work DIR] [--keep] vX.Y.Z
#
# The data is written by the release's own code: a git worktree of the tag, into whose internal/api this script copies
# the generator of that release (tools/releasedata/<tag>/releasedata_test.go, written against that release's API test
# harness) and the projection both sides share (internal/api/releasedata_projection_test.go), and runs it with the build
# tag releasedata. The generator sets up the lab of tools/releasedata/<tag>/lab.yaml through the HTTP API and leaves the
# harness's data directory. This script then removes what a running gateway leaves that is not state (lock and temporary
# files), adds the manifest (go run ./tools/releasedata manifest, with the current code) and replaces
# internal/api/testdata/releases/<tag>/ with the result. Review the diff and commit it; CI never runs this.
#
# The data is written once per release and then frozen: the keys, tokens and the test CA in it are random, so a second
# run gives other bytes, and the reopen test compares with the manifest of the run that is committed.
#
# --work DIR uses DIR (empty or new) instead of a temporary directory; --keep keeps it (the worktree is removed anyway).
# Exit status: 0 written, 1 failed, 2 usage.
set -eu

usage() { echo "usage: generate.sh [--work DIR] [--keep] vX.Y.Z" >&2; exit 2; }
WORK=""
KEEP=""
while [ $# -gt 0 ]; do
	case "$1" in
	--work) [ $# -ge 2 ] || usage; WORK=$2; shift 2 ;;
	--keep) KEEP=1; shift ;;
	-*) usage ;;
	*) break ;;
	esac
done
[ $# -eq 1 ] || usage
tag=$1

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=tools/releasedata/worktree.sh
. "$here/worktree.sh"
rd_check_tag "$tag"
cd "$(git rev-parse --show-toplevel)"
generator="tools/releasedata/$tag/releasedata_test.go"
lab="tools/releasedata/$tag/lab.yaml"
if [ ! -f "$generator" ] || [ ! -f "$lab" ]; then
	echo "releasedata: there is no generator of $tag ($generator and $lab)" >&2
	exit 1
fi
rd_init
rd_worktree "$tag"
commit=$(git rev-parse "$tag^{commit}")

# the generator and the shared projection, behind the build tag, in place of the release's own release data tests
rd_put_generator "$generator"
mkdir -p "$work/out"
echo "releasedata: running the generator of $tag ($commit)"
if ! (cd "$work/src" && CHAOSGW_RELEASEDATA_OUT="$work/out" CHAOSGW_RELEASEDATA_LAB="$repo/$lab" \
	go test -tags releasedata -count=1 -run '^TestWriteTheReleaseData$' -v ./internal/api >"$work/generator.log" 2>&1); then
	tail -n 60 "$work/generator.log" >&2
	echo "releasedata: the generator of $tag failed (the whole log: rerun with --keep, $work/generator.log)" >&2
	exit 1
fi
# a skip is no success: the generator must have run
grep -q '^--- PASS: TestWriteTheReleaseData ' "$work/generator.log" || { tail -n 20 "$work/generator.log" >&2; echo "releasedata: the generator did not run" >&2; exit 1; }

data="$work/out/data"
# lock files: the store's and the auth store's flock targets, empty, made again by every start
rm -f "$data/revisions/.lock" "$data/secrets/auth/auth.json.lock"
# temporary files of atomic writes that a crash would leave (none after a clean close, removed in case)
find "$data" -type f \( -name '*.tmp' -o -name '*.tmp-*' -o -name '.auth-*' -o -name 'generation.*' -o -name '.ca-*' -o -name '.service-token-*' \) -exec rm -f {} +
odd=$(find "$work/out" ! -type f ! -type d)
if [ -n "$odd" ]; then
	echo "releasedata: the data holds something that is no file (a socket, a FIFO or a link):" >&2
	echo "$odd" >&2
	exit 1
fi

go run ./tools/releasedata manifest --release "$tag" --commit "$commit" --dir "$work/out"
rm "$work/out/partial-manifest.json"

size=$(find "$work/out" -type f -exec cat {} + | wc -c | tr -d ' ')
if [ "$size" -gt 1048576 ]; then
	echo "releasedata: the release data has $size bytes, more than 1 MiB: make the lab smaller" >&2
	exit 1
fi

dest="internal/api/testdata/releases/$tag"
rm -rf "$dest"
mkdir -p "$dest"
cp -R "$work/out/data" "$work/out/expected" "$work/out/manifest.json" "$dest/"
chmod -R u=rwX,go=rX "$dest"
echo "releasedata: wrote $dest ($size bytes). Review it (git status, git diff --stat) and commit it."
