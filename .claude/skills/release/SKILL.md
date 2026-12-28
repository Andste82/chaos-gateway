---
name: release
description: Make a release of Chaos Gateway end to end (preparation, release candidate, its tests, the release, its tests, the release data afterwards), following docs/release.md. Takes an optional version X.Y.Z; without one it picks the next version itself.
argument-hint: "[X.Y.Z]"
disable-model-invocation: true
---

# /release [X.Y.Z]

Runs a release of Chaos Gateway from start to end. The maintainer starting `/release` is the go for this release: it is the only way a
release is started, never on your own initiative. `docs/release.md` is the procedure and wins wherever this file disagrees with it; read
it in full first, and the release notes of the release before (`docs/release-notes/`) as the model for the new ones.

Requested version: `$ARGUMENTS` (empty: choose it, step 1).

## Rules for the whole run

- Everything written into the repository (notes, docs, code, commits, pull requests) is in English; the conversation is in the
  maintainer's language.
- Changes go through a pull request, merged with `gh pr merge N --rebase` once its checks are green (the kernel tests in the VM run on
  `main` only). Push with `git -c credential.helper='!gh auth git-credential' push`.
- Wait for runs with a background loop (`until [ "$(gh run view ID --json status --jq .status)" = completed ]; do sleep 30; done`), not
  with foreground sleeps; cancel runs that a newer push made useless.
- A published tag is never moved or reused. When something fails after a tag: find the cause, fix it on `main` with a pull request, and
  make a new candidate (`-rc.N+1`); the steps of "A release that is wrong" in docs/release.md are for a published release only, and only
  with the maintainer's consent.
- The development host has no Docker and no KVM: check images through the registry API (step 4), and leave the VM tests to the workflows.
- Report each phase in a short line (what passed, what runs, how long it still takes).

## 1. The version

- Releases are the tags `vX.Y.Z` on `main`: `git fetch --tags && git tag -l 'v*' --sort=-v:refname`. The previous release is the
  highest one without `-rc`.
- **Given:** it must be `X.Y.Z`, higher than the previous release, and its tag must not exist (an `-rc` of it may exist: that is a
  candidate of this release, see step 3).
- **Not given:** read `git log vPREVIOUS..origin/main` and the open items, and choose by semantic versioning: **major** when the API
  breaks a client (`api/openapi.yaml` removes or changes something a client uses) or an update needs more than `update.sh`; **minor**
  when there is something new for a user (a feature, a setting, an endpoint); **patch** when there are only fixes, dependency updates
  and internal changes. When a candidate `vX.Y.Z-rc.N` exists whose release is not tagged, that release is the version.
- Tell the maintainer the version, the commit it starts from and why, in three lines, and go on unless they object. Pushing the first
  tag (step 3) needs that line to have been shown: tags cannot be taken back.

## 2. Preparation (docs/release.md, "Before the tag", items 3 to 6)

Check what the commit of the candidate needs, and make what is missing in one pull request `release/prepare-X.Y.Z`:

- `docs/release-notes/vX.Y.Z.md`: what is new, what a user may notice, what stays, the update from the previous release (what it
  migrates, the way back) and what is not validated, from the commits and the closed open items since the previous release. `make
  check` runs `internal/docscheck`, which checks the notes.
- `docs/plan.md` (the status line) and `docs/open-items.md` say what the release is and which items stay open with it.
- The record of the stored schemas: `go run ./tools/releasedata record vX.Y.Z`, written last, from the checkout that will be tagged.
  It must be of the commit that is tagged: a later change of `api/openapi.yaml` or `internal/store` needs it again.
- The release data of the previous release exists (`internal/api/testdata/releases/vPREVIOUS/`); if not, make it first (step 7 for
  the previous release), in its own pull request.

Merge the pull request when it is green; its merge commit on `main` is the commit of the candidate.

## 3. Conditions, then the candidate

Before the tag, on the commit that is tagged (docs/release.md items 1, 2, 7, 8):

- The **Tests** run of its push to `main` (`gh run list --workflow ci.yml --commit SHA --event push`) finished green, the job
  "Kernel tests in a VM (KVM)" included. If it still runs, wait; if a newer commit cancelled it, follow item 1 of docs/release.md.
- The last **Nightly tests** run on `main` is green (its jobs release-data and upgrade are items 7 and 8), and the job **Long
  fuzzing** of the last **Weekly tests** run is green. If one is red, find out why before going on; if the last one is old or
  missing, start one (`gh workflow run nightly.yml`, `gh workflow run weekly.yml`).

Then the candidate, `N` one more than the highest `-rc` of this version (1 when there is none):

```sh
git switch main && git pull --ff-only
git tag -a vX.Y.Z-rc.N -m "Chaos Gateway X.Y.Z-rc.N" SHA
git -c credential.helper='!gh auth git-credential' push origin vX.Y.Z-rc.N
```

## 4. Check the candidate

1. The **Release image** run of the tag is green (`gh run list --workflow image.yml --limit 2`, about 25 minutes).
2. `gh release view vX.Y.Z-rc.N --json isPrerelease,isDraft,assets`: a pre-release, not a draft, with the seven files
   (`compose.yaml`, `env.example`, `host-setup.sh`, `install.sh`, `SHA256SUMS`, `uninstall.sh`, `update.sh`).
3. The image has linux/amd64 and linux/arm64, and `:latest` did not move (the entries `unknown/unknown` of the index are the
   attestations):

   ```sh
   tok=$(curl -fsS "https://ghcr.io/token?scope=repository:andste82/chaos-gateway:pull" | python3 -c 'import sys,json;print(json.load(sys.stdin)["token"])')
   acc='Accept: application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json'
   curl -fsSI -H "Authorization: Bearer $tok" -H "$acc" https://ghcr.io/v2/andste82/chaos-gateway/manifests/TAG | grep -i docker-content-digest
   curl -fsS -H "Authorization: Bearer $tok" -H "$acc" https://ghcr.io/v2/andste82/chaos-gateway/manifests/TAG | python3 -c 'import sys,json;print([m.get("platform") for m in json.load(sys.stdin)["manifests"]])'
   ```

4. Start both, they run in parallel: `gh workflow run nightly.yml --ref vX.Y.Z-rc.N` (the update from the previous release with the
   candidate's image, about 100 minutes) and `gh workflow run release-install.yml -f version=X.Y.Z-rc.N` (the published files on
   clean Ubuntu hosts). Both must be green; for the nightly, the job upgrade must have updated from the previous release, not ended
   with "No previous release".

## 5. The release

On the commit of the candidate, never on a later one:

```sh
git tag -a vX.Y.Z -m "Chaos Gateway X.Y.Z" vX.Y.Z-rc.N^{commit}
git -c credential.helper='!gh auth git-credential' push origin vX.Y.Z
```

Check it like the candidate (step 4, items 1 to 3), with these differences: the release is not a pre-release; the image has the tags
`:X.Y.Z`, `:X.Y` and `:X` (no `:0` for a `0.x`), all with the same digest, and `:latest` has it too when this is the highest release
(a hotfix of an older line does not move it). Then `gh workflow run release-install.yml -f version=X.Y.Z` must be green.

## 6. Clean up

Delete the local branches of the merged pull requests and prune the remote ones (`git fetch --prune`). The candidate's pre-release
and tag stay: they were published.

## 7. After the tag: the release data

docs/release.md, "After the tag: the release data": copy `tools/releasedata/vPREVIOUS/` to `tools/releasedata/vX.Y.Z/`, bring the lab
up to what the release can do (what it added belongs into the lab), run `tools/releasedata/generate.sh vX.Y.Z`, run the upgrade test
and explain every difference it reports, and merge it in a pull request `release/data-vX.Y.Z`. The next release refuses to be tagged
without it. If the repository variable `CHAOSGW_PREVIOUS_RELEASE` is set, tell the maintainer to delete it or set it to the new release.

## 8. Report

At the end, a short summary: the version, the commit, the candidate(s), the runs that passed (with their IDs), the image digest, the
pull requests that were merged, and anything that is still open.
