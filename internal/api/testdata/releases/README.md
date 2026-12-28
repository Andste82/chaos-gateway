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
                  reports, the certificate, the CA, the kernel state (linux.json), the projection of what the engine
                  compiled for the active revision (target.json, see releasedata_projection_test.go) and what the TLS
                  responder and, from v1.1.0 on, the NTP server were given (tls-config.json, ntp-config.json) and, from
                  v1.2.0 on, an export of the audit log (audit-export.jsonl)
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

For v1.1.0 it is the lab of v1.0.0 with what 1.1.0 added: IoT and the WireGuard test hub have a DNS domain (`dns.domain`), esp32-42
has a `dns_name` of its own, a camera has a name derived from its name, the hub's client rA was renamed after it was applied, a
second `export_once` client is never exported (the reopen checks that it keeps its private key and is exported once); IoT has the time service with the redirect of hardcoded NTP servers and a probe interval
of its own, Bench has the time service and the probe requests off; a third profile has a time part and a fourth answers with a kiss-o'-death for one server name, the
stored scenario that is never run also has time steps with the other fields of a time fault (an answer and its kiss code, a leap, a
host name, ports and a port range: the generator fails if a field of the release's `TimeFault` is in no stored time part), a third
stored scenario has a time step, the waits `ntp_query_seen` and the check `ntp_queried` and ran to its end (the generator posted the device's NTP queries as the
NTP server does), a second token expires (of the scope overlays). Among the overlays made for a while are the profile with the time part
and two time faults (one for one server, on Bench, whose time service is off). The store is at schema version 2, as v1.1.0 writes it.

For v1.2.0 it is the lab of v1.1.0 with what 1.2.0 added: a second port forward, from the management side to Camera_Hall, and two
faults of Camera_Hall that apply to the connections through it (M35b), an impairment on the target port and an MTU fault of the mode
`icmp` toward the management subnet (with the overlays' leases the MTU fault compiles to the PMTU lookups of the forward, while the
overlay of the profile clock-in-2038 on Camera_Hall overrides the impairment); esp32-42's faults apply to the forward from the uplink.
The compiled output is read once no retired tc class is left (make-before-break keeps one for a moment after its fault lost its
traffic, as cam-stream-lossy does when the profile's overlay comes). The settings have `retention.audit` (4380h, half a year: not the default, and far longer than
the reopen's audit clock) and the deprecated `retention.events`, which is still accepted. The first run of lab-outage has a lease
and was renewed (`run.renew`), an overlay with a lease was renewed and removed (`overlay.renew`), and the audit log was exported
(`GET /audit/export` up to a time before which only the generator wrote, `expected/audit-export.jsonl`, the path in the manifest's
`audit_export`), which records itself (`audit.export`). The reopen exports it again and compares the lines, and checks that the
release's retention of the audit log still applies. The store is at schema version 2, as v1.1.0 and v1.2.0 write it.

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
  audit lines expire there (half a year for v1.2.0, whose lab sets `settings.retention.audit` to 4380h), which it allows for.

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
  data (the old side is in `tools/releasedata/<tag>/releasedata_test.go`). The job runs every set: one whose
  store is at this build's schema version (v1.1.0, v1.2.0) has nothing to go back from and passes as such, and the way back to v1.0.0 (the
  migration 1 to 2, its backups, `schema-restore`) runs every night with v1.0.0's own code.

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
