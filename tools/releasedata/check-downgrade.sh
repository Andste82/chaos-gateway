#!/bin/sh
# Checks the way back from an upgrade with the real code of a release (issue #179, plan D41, docs/development.md "Upgrades and
# schema versions").
#
#   tools/releasedata/check-downgrade.sh [--work DIR] [--keep] vX.Y.Z
#
# The release's own code, from a git worktree of the tag:
#   1. chaosgw of the release is built;
#   2. this checkout's TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade (internal/api) opens the release data of the tag
#      with this build (the migration), makes what is new since (a revision with dns.domain, a run of a time scenario with an NTP
#      check, a token), and leaves the migrated data; the release's `chaosgw schema-check` must refuse it with the schema version.
#      Then store.RestoreBackup (`chaosgw schema-restore`) puts the backups back, and the release's schema check must read it;
#   3. the release's `chaosgw api` is started on the migrated data, not restored: it must stop with the schema version, not run
#      in safe mode on a revision it takes for damaged;
#   4. the release's own tests (in tools/releasedata/<tag>/releasedata_test.go, copied into the worktree) check that its
#      store.Open refuses the migrated store with ErrNewerSchema, and that its gateway reopens the restored data with its
#      revisions, tokens, password, CA, and the run and the audit lines the newer build wrote.
#
# It needs only Go (no Docker, no privileges) and the tag in the checkout (fetch-depth 0); the nightly job release-data runs it
# for the newest release data. --work DIR uses DIR (empty or new) instead of a temporary directory; --keep keeps it.
# When this build writes the store's schema version of the release, there is no migration and nothing to go back from: it says so
# and succeeds. Exit status: 0 the release goes back cleanly (or nothing to go back from), 1 it does not (or the check failed),
# 2 usage.
set -eu

usage() { echo "usage: check-downgrade.sh [--work DIR] [--keep] vX.Y.Z" >&2; exit 2; }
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
manifest="internal/api/testdata/releases/$tag/manifest.json"
[ -f "$generator" ] || { echo "releasedata: there are no tests of $tag ($generator)" >&2; exit 1; }
[ -f "$manifest" ] || { echo "releasedata: there is no release data of $tag ($manifest)" >&2; exit 1; }
rd_init
rd_worktree "$tag"

# 1. the release's chaosgw
echo "releasedata: building chaosgw of $tag"
(cd "$work/src" && go build -o "$work/chaosgw-old" ./cmd/chaosgw)

# 2. the upgrade and the way back, with this build
echo "releasedata: upgrading the release data of $tag with this build and going back"
mkdir -p "$work/out"
if ! CHAOSGW_DOWNGRADE_RELEASE="$tag" CHAOSGW_DOWNGRADE_OLD_CHAOSGW="$work/chaosgw-old" CHAOSGW_DOWNGRADE_OUT="$work/out" \
	go test -tags releasedata -count=1 -run '^TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade$' -v ./internal/api >"$work/upgrade.log" 2>&1; then
	tail -n 60 "$work/upgrade.log" >&2
	echo "releasedata: the upgrade and the way back failed" >&2
	exit 1
fi
if grep -q '^--- SKIP: TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade ' "$work/upgrade.log" && grep -q 'there is no migration to go back from' "$work/upgrade.log"; then
	grep 'there is no migration to go back from' "$work/upgrade.log" | sed 's/^ *[a-z_]*\.go:[0-9]*: /releasedata: /'
	echo "releasedata: this build writes the schema version of $tag: nothing to go back from"
	exit 0
fi
grep -q '^--- PASS: TestTheDataOfTheLastReleaseGoesBackToItAfterAnUpgrade ' "$work/upgrade.log" ||
	{ tail -n 20 "$work/upgrade.log" >&2; echo "releasedata: the upgrade test did not run" >&2; exit 1; }

# 3. the release's API on the migrated data: it stops at the store, before it needs the executor, with the schema version
echo "releasedata: starting chaosgw api of $tag on the migrated data"
m="$work/out/migrated"
status=0
timeout 60 "$work/chaosgw-old" api --state-dir "$m/revisions" --secrets-dir "$m/secrets" --data-dir "$work/old-api-data" \
	--tls-ca-dir "$m/tlsca" --service-token-file "" --service-cert-file "" --kea-socket "" --kea-events-socket "" \
	--socket "$work/none.sock" --listen 127.0.0.1:0 >"$work/old-api.log" 2>&1 || status=$?
if [ "$status" = 0 ] || [ "$status" = 124 ] || ! grep -q 'schema version [0-9]' "$work/old-api.log" || grep -qi 'safe mode' "$work/old-api.log"; then
	cat "$work/old-api.log" >&2
	echo "releasedata: chaosgw api of $tag did not stop with the schema version on the migrated data (exit $status)" >&2
	exit 1
fi
echo "releasedata: chaosgw api of $tag stops: $(grep -o 'schema version [0-9][0-9]*[^:]*' "$work/old-api.log" | head -n 1)"

# 4. the release's own tests on both
rd_put_generator "$generator"
echo "releasedata: the tests of $tag on the migrated and the restored data"
if ! (cd "$work/src" && CHAOSGW_RELEASEDATA_MIGRATED="$m" CHAOSGW_RELEASEDATA_REOPEN="$work/out/restored" \
	CHAOSGW_RELEASEDATA_MANIFEST="$repo/$manifest" CHAOSGW_RELEASEDATA_AFTER="$work/out/after-upgrade.json" \
	go test -tags releasedata -count=1 -run '^(TestTheMigratedStoreIsRefusedByThisRelease|TestReopenTheReleaseDataAfterADowngrade)$' -v ./internal/api \
	>"$work/old.log" 2>&1); then
	tail -n 80 "$work/old.log" >&2
	echo "releasedata: $tag does not go back cleanly (the whole log: rerun with --keep, $work/old.log)" >&2
	exit 1
fi
for test in TestTheMigratedStoreIsRefusedByThisRelease TestReopenTheReleaseDataAfterADowngrade; do
	grep -q "^--- PASS: $test " "$work/old.log" || { tail -n 20 "$work/old.log" >&2; echo "releasedata: $test of $tag did not run" >&2; exit 1; }
done
echo "releasedata: $tag refuses the data of this build and reads it again after chaosgw schema-restore"
