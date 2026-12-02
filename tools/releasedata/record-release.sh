#!/bin/sh
# Writes the record of the stored schemas of a release that is published already, from the files of its tag (issue #179,
# docs/development.md "Upgrades and schema versions").
#
#   tools/releasedata/record-release.sh [--work DIR] [--keep] vX.Y.Z
#
# From v1.1.0 on the record is made before the tag, from the checkout that is tagged (`go run ./tools/releasedata record
# vX.Y.Z`, docs/release.md), and deploy/release-check.sh refuses a tag without it. A release that was tagged before the
# record existed (v1.0.0) gets it from its own tag: a git worktree of the tag gives its api/openapi.yaml and its
# store.SchemaVersion, and the fingerprint of its store's envelope is computed by its own code, with this checkout's
# internal/store/envelope.go copied into it when the release does not have one. The record goes to
# internal/api/testdata/releases/stored-schemas/vX.Y.Z.json; review it and commit it.
#
# Exit status: 0 written, 1 failed, 2 usage.
set -eu

usage() { echo "usage: record-release.sh [--work DIR] [--keep] vX.Y.Z" >&2; exit 2; }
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
rd_init
rd_worktree "$tag"

version=$(sed -n 's/^const SchemaVersion = \([0-9][0-9]*\)$/\1/p' "$work/src/internal/store/store.go")
[ -n "$version" ] || { echo "releasedata: $tag has no const SchemaVersion in internal/store/store.go" >&2; exit 1; }

# the envelope, by the release's own structs; the function is this checkout's when the release has none
if [ ! -f "$work/src/internal/store/envelope.go" ]; then
	cp internal/store/envelope.go "$work/src/internal/store/zz_envelope.go"
fi
cat >"$work/src/internal/store/zz_envelope_print_test.go" <<'EOF'
package store

import "testing"

func TestZZPrintTheEnvelopeFingerprint(t *testing.T) { t.Log("envelope " + EnvelopeFingerprint()) }
EOF
if ! (cd "$work/src" && go test -count=1 -run '^TestZZPrintTheEnvelopeFingerprint$' -v ./internal/store >"$work/envelope.log" 2>&1); then
	cat "$work/envelope.log" >&2
	echo "releasedata: cannot compute the envelope of $tag" >&2
	exit 1
fi
envelope=$(sed -n 's/.*envelope \(sha256:[0-9a-f]\{64\}\)$/\1/p' "$work/envelope.log" | head -n 1)
[ -n "$envelope" ] || { cat "$work/envelope.log" >&2; echo "releasedata: the envelope of $tag was not printed" >&2; exit 1; }

go run ./tools/releasedata record "$tag" --spec "$work/src/api/openapi.yaml" --store-schema-version "$version" --envelope "$envelope"
