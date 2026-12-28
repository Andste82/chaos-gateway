# Releasing

How a release of Chaos Gateway is made. It is for the maintainers; users read the [installation guide](install.md). A release is a tag
`vMAJOR.MINOR.PATCH` on a commit of `main`. Pushing the tag starts `.github/workflows/image.yml`, which builds the multi-arch image
(linux/amd64 and linux/arm64), pushes it to `ghcr.io/andste82/chaos-gateway` and makes the GitHub release with the files of the deployment.
Nothing else is needed: the workflow uses the `GITHUB_TOKEN` of the job and has no secret.

## Before the tag

1. `main` is green in CI at the commit you tag: every job of the **Tests** workflow (`ci.yml`) in the run of its push to `main`, the
   kernel tests in the VM included, which run on the commits of `main` only (`image.yml` counts no run of a pull request). `main` has one
   queue: of the commits that wait behind a running run only the newest runs, the others are cancelled and have no verdict. Tag a commit
   whose run finished green, the newest one of a burst of merges does. To tag another one, re-run its run (Actions > Tests > the run >
   Re-run all jobs) when no run of `main` is running or waiting: a re-run waits in the same queue, so it would replace the run that waits
   there (that commit then has no verdict either), and a newer commit of `main` replaces the re-run. Afterwards check that the head of
   `main` has a run, and re-run it too if not.
2. The last scheduled **Nightly tests** run is green, or a manual run on that commit is: it runs the level 2 tests on clean Ubuntu 24.04
   and 26.04 hosts (`gh workflow run nightly.yml`). A release that was never installed on a clean host is not tested (`TestInstallAndUninstallOnCleanUbuntuHosts` is part of that run: it installs, removes and installs again with the scripts of the checkout and the image of the run, not with the files of a published release). The job **Long fuzzing** of the last scheduled **Weekly tests** run is green too (it was a job of the Nightly until 2026-12-28; the emulated jobs of the Weekly are no condition of a release, P7-CI-01): a run on `main` is enough, as the fuzz targets change rarely, and `gh workflow run weekly.yml` starts one (all four jobs, up to six hours).
3. `docs/release-notes/vMAJOR.MINOR.PATCH.md` exists and is true: it names what the release contains and what is not validated. The release
   uses that file as its text; without it the text is generated from the commits and the workflow says so as a warning. A release candidate
   needs no notes of its own, but see the note after item 8.
4. `docs/plan.md` and `docs/open-items.md` say what the release is (the status line, the open items that stay open).
5. **The record of the stored schemas** of the release is committed (issue #179, plan D41): `go run ./tools/releasedata record vX.Y.Z`
   writes `internal/api/testdata/releases/stored-schemas/vX.Y.Z.json` from the checkout that will be tagged (the sha256 of
   `api/openapi.yaml`, the store's schema version and the fingerprints of what a revision file holds); merge it, then tag that merge.
   `deploy/release-check.sh` refuses the tag when the record is missing or not of the tagged commit, and the test of the stored schemas
   compares every later change with it. The check skips a release candidate, but not the release that is tagged on its commit (see the
   note after item 8). **A fix after the record** that changes `api/openapi.yaml` or `internal/store` (one found in a candidate, say)
   needs the record again, from the fixed checkout, before the release is tagged: `deploy/release-check.sh` refuses a record of another
   spec, and when the fix changes a stored schema the test of the stored schemas fails on `main` until then. Its message also offers a
   higher `store.SchemaVersion`, which is for a release that is published; before the tag no user has the recorded schemas, so record
   again instead. The fixed commit is a new candidate.
6. **The release before it has its release data** (`internal/api/testdata/releases/<previous tag>/`, see "After the tag" below):
   `deploy/release-check.sh` refuses the tag otherwise, because nothing would test that this release reads what that one wrote.
7. **The way back from the previous release is green**: the nightly job `release-data` (the previous release refuses the data of this
   build and reads it again after `chaosgw schema-restore`, with its own code); by hand `tools/releasedata/check-downgrade.sh vPREVIOUS`.
   When the store's schema version goes up in the release, its notes say so and how to go back ([recovery](recovery.md#going-back-to-an-older-release)).
8. **The update from the previous release is green**: the nightly job `upgrade` (`TestUpgradeFromThePreviousReleaseOnCleanUbuntuHosts`)
   installs the previous published release on clean Ubuntu 24.04 and 26.04 hosts as a user does (pinned with `--version` on 24.04, as the
   README gives it on 26.04: the tag `latest`, updated with a plain `update.sh`), updates it to the image of the run with
   the `update.sh` that release installed, checks that the configuration, the revisions, a token, the CA and the DHCP leases are kept, and
   that the way back works. Every night runs it on `main`, from the newest release before it, which the job finds in the tags
   (`tools/releasedata/previous-release.sh`); nothing has to be set. The run that counts is the one on the commit you tag, the
   candidate's (see the note below): the job builds the image from the ref it is started on, and `--ref` takes the candidate's tag:

   ```sh
   gh workflow run nightly.yml --ref v1.1.0-rc.1                                  # the candidate's tag; it updates from the release before
   gh workflow run nightly.yml --ref v1.1.0-rc.1 -f previous_release=1.0.0      # or from a release you name, without the v
   ```

   A run on `main` tests `main` as it is then, which may be past the candidate, and finds a problem early. The repository variable
   `CHAOSGW_PREVIOUS_RELEASE` overrides the release the nights update from (for example an older one); it is not needed. Only where no
   release exists before the commit the job `upgrade` ends with the notice "No previous release", which is not a pass. A run costs two
   KVM runners for about 100 minutes.

**The candidate's commit becomes the release.** The release is tagged on the commit of the candidate that was tested (below), and
`deploy/release-check.sh` checks the release on that commit, not on a later one. So the commit of a candidate that is meant to become the
release already has what the release needs: the release notes (item 3), the record of the stored schemas (item 5) and the release data of
the release before it (item 6). A candidate made without them can be tested, but the release then needs a new commit, and that commit a new
candidate.

## The first release, and every release after it: a candidate first

The workflow has run only on branches so far; a tag is its first real run. Publish a **release candidate** first. The candidate takes the
same path as the release, but it is marked as a pre-release on GitHub and does not move the tag `latest`:

```sh
git switch main && git pull --ff-only
git tag -a v1.0.0-rc.1 -m "Chaos Gateway 1.0.0-rc.1"
git push origin v1.0.0-rc.1
```

What the workflow does for a tag, in this order, and what stops it:

| Step | Stops the release when |
|---|---|
| `deploy/release-check.sh` | the tag is not `vMAJOR.MINOR.PATCH` (with an optional `-rc.1`), or its commit is not on the history of `main`; for a release, the record of its stored schemas is missing or not of its commit, or the release before it has no release data |
| check of CI | the *Tests* workflow (`ci.yml`) has no successful run for the tagged commit (it failed, still runs, or was cancelled, also by a newer commit of `main` while it waited: re-run it in *Actions* > *Tests*, then re-run the *Release image* run) |
| smoke test of the amd64 image and of the arm64 image (under qemu-user) | a binary or a tool does not start, a pinned version is not the pinned one, Kea does not accept its configuration |
| build and push of the multi-arch image | the build fails |
| check of the manifest | the pushed image does not hold both platforms |
| release and upload | none: the release is made if it does not exist, and the files are replaced if they do; a release that exists gets its pre-release and Latest flags set again |

It pushes `:1.0.0-rc.1` for the candidate. For a release `v1.2.3` it pushes `:1.2.3`, `:1.2`, `:1` (no `:0` for a `v0.x`) and, if it is the highest release version of the tags on `main`,
`:latest` (a hotfix `v1.0.1` made after `v1.1.0` does not move `:latest` or the *Latest* mark of the GitHub release back; `deploy/release-check.sh --is-newest` decides).
The files `compose.yaml`, `host-setup.sh`, `install.sh`, `update.sh`, `uninstall.sh`, `env.example` and `SHA256SUMS` are attached to the release.

### The package must be made public once

The first push creates the package `chaos-gateway` on ghcr.io as **private**. The one-line installation of the guide pulls without a login, so
make the package public once: on GitHub, the repository's *Packages* > `chaos-gateway` > *Package settings* > *Change visibility* > *Public*.
Until then `docker pull` needs `docker login ghcr.io` with a token that has `read:packages`. The image carries the label
`org.opencontainers.image.source`, which links the package to the repository.

### Check the candidate

```sh
gh run list --workflow image.yml --limit 1                          # the run of the tag is green
docker buildx imagetools inspect ghcr.io/andste82/chaos-gateway:1.0.0-rc.1      # linux/amd64 and linux/arm64
gh release view v1.0.0-rc.1                                          # a pre-release, with the seven files
```

Then install it on a clean Ubuntu host as a user would, and run through the user guide's first steps:

```sh
curl -fsSL https://github.com/Andste82/chaos-gateway/releases/download/v1.0.0-rc.1/install.sh | sudo sh -s -- --version 1.0.0-rc.1 --test-interface lan0
```

A workflow does that on clean Ubuntu 24.04 and 26.04 hosts in a VM, with the files of the release from GitHub and the image from ghcr.io, and
then goes through the setup wizard, `uninstall.sh`, `install.sh` again and `uninstall.sh --purge` (`TestInstallFromTheReleaseOnCleanUbuntuHosts`):

```sh
gh workflow run release-install.yml -f version=1.0.0-rc.1
```

When the candidate is good, tag the release on the same commit, which has the release notes, the record of the stored schemas and the release
data of the release before it (see "The candidate's commit becomes the release" above); a later commit of `main` with fixes is a new candidate
first:

```sh
git tag -a v1.0.0 -m "Chaos Gateway 1.0.0" v1.0.0-rc.1^{commit}
git push origin v1.0.0
```

## After the tag: the release data

Every release leaves the data its own code wrote, which every later build has to open (`internal/api/testdata/releases/<tag>/`, the
test `TestTheDataOfEveryEarlierReleaseOpensWithThisBuild`). Write it once the tag exists, and merge it before the next release:

1. Copy `tools/releasedata/<previous tag>/` to `tools/releasedata/<tag>/` and bring the generator and the lab up to what the release can
   do (a field, a kind or a step the release added belongs into the lab). It is written against the API test harness of the tag.
2. `tools/releasedata/generate.sh <tag>` runs it in a worktree of the tag and writes the data and its manifest.
3. Run the upgrade test; each difference it reports is a bug, or an entry of `upgradeDifferences`, `releaseDataDifferences` or
   `overlayDifferences` with its reason and its `Notes`: the release that brings the change, whose notes must say it in their section
   "Upgrading from <this release>" (docs/development.md, "Upgrades and schema versions").
4. Nothing to set for the nightly upgrade test: from the first night after the tag it updates from the new release on its own. If the
   repository variable `CHAOSGW_PREVIOUS_RELEASE` is set as an override, delete it or set it to the new release.

## A release that is wrong

A tag that was published is never moved or reused: people have pulled the image. Withdraw it and publish the next patch version.

```sh
gh release delete v1.0.1 --yes               # the release and its files; the tag stays until you delete it
git push origin :refs/tags/v1.0.1
```

The image versions are deleted on GitHub, under the package's *Package settings* (or with the REST API `DELETE /user/packages/container/chaos-gateway/versions/ID`);
`:latest` is moved by the next release, and until then a pull of `latest` gives the version you withdrew unless you re-run the workflow of the
previous tag (*Actions* > *Release image* > *Re-run*; delete the tag of the withdrawn version first, as above, or the previous tag is not the newest release). Hosts that have the bad version go back with
`sudo /opt/chaosgw/update.sh --version OLD`, as long as the configuration was not migrated to a newer schema (the update script refuses a
configuration that the old version cannot read); after a migration, `chaosgw schema-restore` of the bad version comes first
([recovery](recovery.md#going-back-to-an-older-release)).

A run of the workflow that failed in the middle is started again with *Re-run failed jobs*: the release is made only if it does not exist and its
files are replaced.
