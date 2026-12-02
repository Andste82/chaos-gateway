# Release data

The data directories that earlier releases of Chaos Gateway wrote, for the test that an update keeps them (issue #179,
docs/development.md "Upgrades and schema versions"). `internal/api/releasedata_test.go` opens a copy of each with the
current build, as an update does, and checks that the gateway comes up with everything the release left.

## Layout

```
<tag>/
  manifest.json   what the generator knew (tokens, passwords, ids, keys, the simulated host, the clocks), the schema
                  versions the release stored and the sha256 of every file below
  data/           the API test harness's data directory as the release left it after a clean stop: the store
                  (revisions/), the secrets (WireGuard keys, auth, the HTTPS certificates), the audit log, the runs and the
                  idempotency keys (api/), the test CAs (tlsca/), the captures and the service token (service/token)
  expected/       what the release's API served from that data: the revisions, the exports, the object views, the run
                  report, the certificate, the CA, the kernel state (linux.json) and the projection of what the engine
                  compiled for the active revision (target.json, see releasedata_projection_test.go)
```

The lab of each release is `tools/releasedata/<tag>/lab.yaml` and the generator that set it up through the release's own
HTTP API is `tools/releasedata/<tag>/releasedata_test.go`. For v1.0.0 it is: two LANs (IoT names a domain in its DHCP
options, Bench names none anywhere and hands out a custom option), a WireGuard test hub with four clients (generated and
provided keys, a disabled one, an `export_once` one that was exported), a management hub with one client, a link with
BGP, devices (one trusts the test CA), groups, two access rules whose order matters (an allow for one device before a
reject for its network), a port forward, five faults, two profiles (one with a DNS and a TLS part), a probe, two stored
scenarios (one with a run that passed, one with a DNS, a TLS, a DHCP and a profile step and the DNS and TLS checks), a
capture, an installed HTTPS certificate, tokens of the scopes read, overlays and full (one expiring, one revoked), a
changed admin password (hashed with the release's own cost, as `chaosgw admin reset-password` sets it, not with the
harness's test cost) and eight revisions: superseded ones, the active one (5, confirmed after it waited), a rolled back
one (6), a discarded id (7) and a candidate (8). For a while the generator also gives two devices a lease and makes the
faults v1.0.0 keeps only as overlays (the profile with the DNS and TLS part, a DNS fault, a TLS case, two DHCP actions):
what the release compiled with them is in `expected/overlays/`, and they are gone again before the data is closed.

## Test secrets

The keys, tokens, passwords and CAs in these directories are **test secrets** that the generator made for this purpose.
No gateway ever used them. Never install anything from here: above all, never let a device trust `tlsca/test-ca.pem`,
whose private key is public in this repository. A secret scanner that reports them may allowlist this directory.

## Rules

- **Never edit a file by hand.** The test checks every file against the sha256 of the manifest. `.gitattributes` keeps
  the bytes (no line-ending conversion).
- **Never write the data of a release again** to make the test pass. The data is written once, after the release, and is
  frozen: what changed is this build, and the test says what. A difference in what the old data compiles to, or in what
  the API serves from it, is either a bug or an entry with its reason in `upgradeDifferences`, `releaseDataDifferences`
  or `overlayDifferences` of `releasedata_test.go`, and a line in the release notes: the entry's `Notes` names the
  release and what its notes say (`TestEveryAcceptedDifferenceOfAnUpgradeIsInTheReleaseNotes`).
- **The harness's host must stay** the one the data was written on (`manifest.json` `host`;
  `TestTheSimulatedHostIsTheOneTheReleaseDataWasWrittenOn`). If a change of the harness moves a link, a MAC or an address,
  keep the old host for the reopen instead.
- The certificates in the data are valid until 2036; the API clock of the reopen is set to the end of the generator's,
  the audit log's to an hour after the data was written, so that nothing in it expires with time. The downgrade check
  runs with the real audit clock (the release keeps what it writes); a year after the data was written the release's own
  audit lines expire there, which it allows for.

## The records of the stored schemas, and the way back

- `stored-schemas/<tag>.json` is what a release stored: its store schema version (`store.SchemaVersion`), the sha256 of its
  `api/openapi.yaml` and the fingerprints of the schemas a revision file holds and of the store's envelope. It is written
  before the tag (`go run ./tools/releasedata record vX.Y.Z`, docs/release.md) and `deploy/release-check.sh` refuses a tag
  without it. The test of the stored schemas (`tools/releasedata`) compares HEAD with the newest record on every pull
  request: a stored schema that changed needs a higher `store.SchemaVersion`, with a migration, or, while the newest record's
  release is not tagged yet, the record made again from the fixed checkout. v1.0.0 was tagged before
  the records existed; its record was made from the tag with `tools/releasedata/record-release.sh v1.0.0`.
- `compatible-schema-changes.json` lists changes of a stored schema since the newest record that the release reads all the
  same (`since`, `schema`, `fingerprint`, `reason`): each entry is reviewed, and it is stale once the next record is made.
- `tools/releasedata/check-downgrade.sh <tag>` (the nightly job `release-data`) upgrades the data of a release with this build
  and goes back with `chaosgw schema-restore`: the release's own code must refuse the migrated data and read the restored
  data (the old side is in `tools/releasedata/<tag>/releasedata_test.go`).

## What is not covered here

The release data is the API's data directory. Two kinds of state of a real gateway are outside it and are not written by
the API harness: Kea's lease database (written by Kea; the harness's DHCP server keeps leases in memory) and the
executor's state file (written by the executor process, which the harness replaces by a simulated kernel). The level 2
upgrade test covers both.

## Adding a release

After a release vX.Y.Z is tagged: copy the generator and the lab of the release before it to `tools/releasedata/vX.Y.Z/`,
adapt them to vX.Y.Z's harness and API (add what the release brought, keep what the earlier one had), run
`tools/releasedata/generate.sh vX.Y.Z`, review the diff and commit it with the generator. The reopen test then opens it
with every later build.
